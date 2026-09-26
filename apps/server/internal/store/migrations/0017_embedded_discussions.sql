-- Embedded discussions: a post's discussion becomes replies in its own channel.
--
-- Why this migration exists
-- ------------------------
-- A discussion used to be a real `conversations` row of kind 'group', created
-- lazily on the first comment. That was load-bearing in two ways, and both were
-- problems:
--
--   * Every discussion a channel ever had appeared in the chat list as its own
--     chat, and opening one navigated away from the channel it belonged to.
--   * perms.kindMinRole floors CanPost at admin for channels, and subscribers
--     could still reply -- because their reply lived in a separate conversation
--     with ordinary permissions. That escape hatch is exactly what made the
--     channel floor safe, and it disappears the moment a reply is a message in
--     the channel's own stream. can_comment replaces it.
--
-- A reply is now an ordinary channel message that additionally names the post it
-- answers. It shares the channel's sequence space, so ordering, keyset paging,
-- /difference sync and the realtime fan-out all apply to it unchanged and there
-- is no second conversation to keep consistent with the first.
--
-- What this migration destroys
-- ----------------------------
-- It is irreversible. Discussion messages are copied into their parent channel
-- and the discussion conversations are then dropped, so two things are lost
-- deliberately:
--
--   * Ordering. A reply's position is its new sequence in the channel, not when
--     it was written, so a long discussion becomes one contiguous block of
--     replies sitting where this migration ran rather than interleaved with the
--     posts it answers. The alternative -- renumbering the channel so the
--     interleaving is exact -- means rewriting every sequence in the channel and
--     invalidating every client's read watermark and every reply_to_seq in it.
--
--   * Unread state. A discussion had its own per-member last_read_seq. A moved
--     reply is read or unread according to the channel's watermark instead, so
--     somebody who had read a discussion is not marked as having read it as
--     channel messages. Recipients of a channel notification covering the block
--     is the best available approximation.
--
-- Neither is recoverable afterwards. Run this against a backup.
--
-- Known limitation: a discussion whose post was already deleted is not
-- identifiable. channel_threads cascades away with the post, leaving the
-- conversation behind with no pointer to it, and nothing in the schema
-- distinguishes such an orphan from an ordinary group. Those are left in place
-- as normal group chats. Before running, this finds them for manual cleanup:
--
--   select c.id, c.title, c.created_at from conversations c
--   where c.kind = 'group'
--     and not exists (select 1 from conversation_members m where m.conversation_id = c.id)
--   order by c.created_at;

-- ---- schema ----------------------------------------------------------------

-- Admin-controlled per chat. false hides the discussion affordance and refuses
-- new replies; existing replies stay readable so turning it off is reversible
-- and does not delete anyone's comments.
alter table conversations
    add column discussions_enabled boolean not null default true;

-- The post a message answers. Null on an ordinary channel post. A reply's own
-- thread_root_id is never another reply, so a discussion is exactly one level
-- deep and cannot nest.
--
-- Deliberately not a foreign key: messages is hash-partitioned by
-- conversation_id, and PostgreSQL does not support a foreign key from a
-- partitioned table to itself. The service resolves the root within the same
-- conversation, and the partial index below is what makes that cheap.
alter table messages
    add column thread_root_id uuid;

-- Serves both the reply listing and the per-post reply count that the channel
-- feed renders. Partial, because the overwhelming majority of messages are not
-- replies and must not be indexed for a lookup they never answer.
create index messages_thread_root_idx
    on messages (conversation_id, thread_root_id, seq)
    where thread_root_id is not null;

-- ---- backfill --------------------------------------------------------------

-- The mapping from each reply's old position to its new one. Materialised as a
-- temp table rather than a CTE because it is needed by three statements below and
-- a CTE cannot be referenced across them. on commit drop because every migration
-- runs inside the transaction that records it.
create temp table discussion_backfill (
    thread_conversation_id uuid not null,
    channel_id             uuid not null,
    post_message_id        uuid not null,
    old_seq                bigint not null,
    new_seq                bigint not null,
    primary key (thread_conversation_id, old_seq)
) on commit drop;

-- Reserve each channel's block of sequence numbers before any row claims one, so
-- the numbers below cannot collide with a concurrent insert. Done first, and
-- counted from the same rows that will be moved, so the reservation is exact.
with needed as (
    select ct.conversation_id as channel_id, count(*) as n
    from channel_threads ct
    join messages m on m.conversation_id = ct.thread_conversation_id
    group by ct.conversation_id
)
update conversations c
set last_seq = c.last_seq + needed.n
from needed
where c.id = needed.channel_id;

-- Assign the new numbers. read in the same statement as the row_number base, so
-- it sees the last_seq the update above just committed within this transaction.
insert into discussion_backfill (
    thread_conversation_id, channel_id, post_message_id, old_seq, new_seq
)
select m.conversation_id,
       ct.conversation_id,
       ct.post_message_id,
       m.seq,
       c.last_seq + row_number() over (partition by m.conversation_id order by m.seq)
from channel_threads ct
join messages m on m.conversation_id = ct.thread_conversation_id
join conversations c on c.id = ct.conversation_id;

-- Copy the replies across. id is carried over unchanged: message_keys already
-- guarantees it is unique per conversation, and the client keeps addressing
-- these messages by the id it was given before the move.
--
-- reply_to_seq named a position in the old conversation's sequence space, which
-- no longer exists once the rows move, so it is re-pointed through the same
-- mapping. It is left null when the target is not itself being moved -- a reply
-- to something that was deleted, say -- rather than carrying a number that now
-- points at an unrelated message in the channel.
insert into messages (
    id, conversation_id, seq, sender_id, client_message_id, kind, content,
    reply_to_seq, edited_at, deleted_at, created_at, thread_root_id
)
select m.id,
       b.channel_id,
       b.new_seq,
       m.sender_id,
       m.client_message_id,
       m.kind,
       m.content,
       (select rb.new_seq
          from discussion_backfill rb
         where rb.thread_conversation_id = m.conversation_id
           and rb.old_seq = m.reply_to_seq),
       m.edited_at,
       m.deleted_at,
       m.created_at,
       b.post_message_id
from messages m
join discussion_backfill b
  on b.thread_conversation_id = m.conversation_id
 and b.old_seq = m.seq;

-- Re-point the idempotency records before the old conversations go away.
-- message_keys.conversation_id is a foreign key with on delete cascade, so
-- leaving these rows pointing at a discussion would delete them and silently
-- break the send-retry contract for every message that had one.
update message_keys k
set conversation_id = b.channel_id,
    seq = b.new_seq
from discussion_backfill b
where k.conversation_id = b.thread_conversation_id
  and k.seq = b.old_seq;

-- Drop the discussions themselves. Cascades to their messages (already copied
-- above), their memberships, and any pins, drafts or folders pointing at them,
-- which is the point: a discussion must not survive in the chat list.
delete from conversations c
where exists (
    select 1 from channel_threads ct where ct.thread_conversation_id = c.id
);

drop table channel_threads;
