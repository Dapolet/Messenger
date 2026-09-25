-- 0011_polls_etc.sql
-- Rich message kinds: interactive polls, plus audio/video file kinds backing
-- voice messages and stickers.
--
-- 1. poll_votes mirrors the message_reactions pattern: one row per voter per
--    poll (primary key (message_id, user_id)), keyed by message so a vote
--    survives soft-delete tombstones of peers but is refused for deleted
--    messages by the service. chat_id mirrors the message's conversation for
--    partition-scoped querying. Counts are never stored on the message row;
--    they are derived here and projected per-observer.
--
-- 2. files.kind widens to audio/video (voice clips, future round/video, and
--    sticker payloads still ride the image path).
--
-- 3. file_accessible (last redefined by 0009) is extended so voice/sticker
--    file downloads work the moment the message is shared in a conversation.
--
-- 4. search_tsv (0006) is rebuilt to also project the poll question into the
--    searchable body text.

create table poll_votes (
    message_id uuid not null,
    chat_id    uuid not null references conversations(id) on delete cascade,
    user_id    uuid not null references users(id) on delete cascade,
    option_id  int not null check (option_id > 0),
    voted_at   timestamptz not null default now(),
    primary key (message_id, user_id)
);

create index poll_votes_chat_idx on poll_votes (chat_id, message_id);
create index poll_votes_user_idx on poll_votes (user_id);

alter table files drop constraint files_kind_check;
alter table files add constraint files_kind_check check (kind in ('photo', 'file', 'thumb', 'audio', 'video'));

-- Replaces 0009's file_accessible with one that also grants access when the
-- file is referenced by a voice or sticker message in a conversation the
-- requester belongs to.
create or replace function file_accessible(file_id uuid, requester uuid)
returns boolean language sql stable as $$
  select exists (
    select 1 from files f
    where f.id = file_id and f.owner_id = requester
  ) or exists (
    select 1
    from users o
    join files fo on fo.id = file_id and fo.owner_id = o.id
    where o.avatar_file_id = fo.id
      and (
        o.id = requester
        or (o.privacy->>'profile_photo') = 'everyone'
        or (
          (o.privacy->>'profile_photo') = 'contacts'
          and exists (
            select 1
            from conversation_members me2
            join conversation_members peer2 on peer2.conversation_id = me2.conversation_id
            join conversations cv2 on cv2.id = me2.conversation_id
            where cv2.kind = 'direct'
              and me2.user_id = o.id
              and peer2.user_id = requester
          )
        )
      )
  ) or exists (
    select 1
    from messages m
    join conversation_members cm on cm.conversation_id = m.conversation_id
    where cm.user_id = requester
      and m.deleted_at is null
      and (
        m.content @> jsonb_build_object(
          'media', jsonb_build_object('file', jsonb_build_object('id', file_id::text))
        )
        or m.content @> jsonb_build_object(
          'voice', jsonb_build_object('file', jsonb_build_object('id', file_id::text))
        )
        or m.content @> jsonb_build_object(
          'sticker', jsonb_build_object('file', jsonb_build_object('id', file_id::text))
        )
      )
  ) or exists (
    select 1
    from files parent
    join messages m on m.content @> jsonb_build_object(
      'media', jsonb_build_object('file', jsonb_build_object('id', parent.id::text))
    )
    join conversation_members cm on cm.conversation_id = m.conversation_id
    where parent.thumbnail_of = file_id
      and file_id in (select id from files where kind = 'thumb')
      and cm.user_id = requester
      and m.deleted_at is null
  )
$$;

-- 0006 built search_tsv from text + media captions. Poll questions are
-- searchable too, and the generated column cannot be altered in place, so the
-- column (and the GIN index over it) is rebuilt with the poll leaf included.
drop index if exists messages_search_tsv_idx;
alter table messages drop column search_tsv;
alter table messages add column search_tsv tsvector generated always as (
    to_tsvector('simple', coalesce(content #>> '{text,text}', ''))
    || to_tsvector('simple', coalesce(content #>> '{media,caption}', ''))
    || to_tsvector('simple', coalesce(content #>> '{poll,poll,question}', ''))
) stored;
create index messages_search_tsv_idx on messages using gin (search_tsv);