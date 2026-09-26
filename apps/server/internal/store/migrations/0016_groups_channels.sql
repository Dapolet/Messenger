-- Groups and broadcast channels.
--
-- Design constraint: a group is designed to hold ~200k members, so nothing here
-- may make a per-member cost proportional to the membership size. Concretely:
--
--   * conversations.member_count is denormalized, because COUNT(*) over 200k
--     members on every chat-list row is not affordable. It is written in the
--     same transaction as the membership row it reflects, so ordinary operation
--     cannot drift; there is no reconcile job in this migration and any drift
--     from out-of-band writes would need one.
--   * conversation_member_permissions and chat_send_state are deliberately
--     sparse. A 200k-member group normally holds zero rows in each: overrides
--     exist only for members whose permissions differ from their role, and
--     send state only for members who have actually posted to a chat with slow
--     mode enabled.
--   * join_requests and invite_links are indexed on the live predicate, not on
--     the full history, so a chat that has churned through many applicants
--     keeps a small hot index.

-- Conversation-level group/channel settings. conversations.kind already
-- admits 'group' and 'channel' (migration 0001) and conversation_members.role
-- already admits 'owner'/'admin'/'member'; nothing in 0001-0014 ever wrote
-- either, so this migration only adds the attributes those kinds need.
alter table conversations
    add column description text not null default '',
    add column avatar_file_id uuid,
    -- Kept in step with the member row count by the same transaction.
    add column member_count integer not null default 0,
    -- Seconds between a member's messages. 0 disables slow mode.
    add column slow_mode_seconds integer not null default 0
        check (slow_mode_seconds between 0 and 86400);

-- Per-member deviations from the role's default permission set. Keys are the
-- strings in internal/perms (e.g. 'can_delete_others'); unknown keys are
-- rejected at the service boundary rather than stored, so a typo cannot
-- silently widen or narrow someone's authority.
--
-- The columns are grant_perms/revoke_perms rather than grant/revoke because the
-- latter are reserved words in PostgreSQL and would have to be quoted in every
-- query that reads or writes this table.
create table conversation_member_permissions (
    conversation_id uuid not null references conversations(id) on delete cascade,
    user_id         uuid not null references users(id) on delete cascade,
    grant_perms     text[] not null default '{}',
    revoke_perms    text[] not null default '{}',
    updated_at      timestamptz not null default now(),
    primary key (conversation_id, user_id),
    check (grant_perms <> '{}' or revoke_perms <> '{}')
);
create index conversation_member_permissions_user_idx
    on conversation_member_permissions (user_id);

-- Last successful send per member, consulted only for chats with
-- slow_mode_seconds > 0.
create table chat_send_state (
    conversation_id uuid not null references conversations(id) on delete cascade,
    user_id         uuid not null references users(id) on delete cascade,
    last_sent_at    timestamptz not null,
    primary key (conversation_id, user_id)
);

-- Shareable join links. Only the sha256 of the token is persisted; the
-- plaintext is returned once at creation and never recoverable. It is compared
-- with a constant-time equality so a timing side channel cannot confirm a
-- candidate token byte by byte.
create table invite_links (
    id                uuid primary key default gen_random_uuid(),
    conversation_id   uuid not null references conversations(id) on delete cascade,
    created_by        uuid not null references users(id) on delete cascade,
    token_hash        bytea not null unique,
    label             text not null default '',
    requires_approval boolean not null default true,
    -- null = unlimited uses
    max_uses          integer check (max_uses is null or max_uses > 0),
    use_count         integer not null default 0 check (use_count >= 0),
    expires_at        timestamptz,
    revoked_at        timestamptz,
    created_at        timestamptz not null default now()
);
-- The link list only ever shows live links, so the partial index keeps that
-- read proportional to live links rather than to all links ever issued.
create index invite_links_live_idx on invite_links (conversation_id, created_at desc)
    where revoked_at is null;

-- Applications to join an approval-gated chat. status is kept as a column
-- rather than deleted on decision so the decision can be shown to the
-- applicant and audited.
create table join_requests (
    id              uuid primary key default gen_random_uuid(),
    conversation_id uuid not null references conversations(id) on delete cascade,
    user_id         uuid not null references users(id) on delete cascade,
    invite_link_id  uuid references invite_links(id) on delete set null,
    note            text not null default '',
    status          text not null default 'pending'
                        check (status in ('pending', 'approved', 'rejected')),
    decided_by      uuid references users(id) on delete set null,
    decided_at      timestamptz,
    created_at      timestamptz not null default now(),
    check ((status = 'pending') = (decided_at is null))
);
-- At most one live request per user per chat. Re-applying after a rejection
-- updates the decided row back to pending rather than inserting a duplicate.
create unique index join_requests_pending_uniq
    on join_requests (conversation_id, user_id) where status = 'pending';
-- Admins only ever list the queue, never history.
create index join_requests_queue_idx
    on join_requests (conversation_id, created_at desc) where status = 'pending';

-- Per-post view tracking for channels. Dedup is per (post, viewer) so a client
-- that retries a view beacon cannot inflate the count.
create table message_views (
    conversation_id uuid not null references conversations(id) on delete cascade,
    message_id      uuid not null,
    user_id         uuid not null references users(id) on delete cascade,
    viewed_at       timestamptz not null default now(),
    primary key (message_id, user_id),
    foreign key (conversation_id, message_id)
        references messages (conversation_id, id) on delete cascade
);

-- A channel post's discussion is a real conversation, so sequence allocation,
-- keyset pagination, unread watermarks, /difference sync, the realtime fan-out
-- and moderation all apply to it with no changes to the message pipeline.
-- Thread members are the people who chose to comment, not the channel's
-- subscribers, so a 200k-subscriber channel does not multiply into 200k thread
-- memberships.
--
-- The channel's own id is stored as conversation_id, matching messages, because
-- the composite foreign key below names columns in both tables and messages has
-- no channel_id.
create table channel_threads (
    conversation_id       uuid not null references conversations(id) on delete cascade,
    post_message_id       uuid not null,
    thread_conversation_id uuid not null unique references conversations(id) on delete cascade,
    created_at            timestamptz not null default now(),
    primary key (conversation_id, post_message_id),
    foreign key (conversation_id, post_message_id)
        references messages (conversation_id, id) on delete cascade
);

-- Denormalized view total so reading a post's counter is O(1). Kept in step
-- with message_views by the same transaction that inserts the view row.
alter table messages add column view_count integer not null default 0;

-- The chat list is ordered and filtered on kind now that group and channel
-- rows can exist, and the public preview endpoint resolves a chat by id.
create index conversations_kind_idx on conversations (kind);
