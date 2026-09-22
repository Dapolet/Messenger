-- 0003_files.sql
-- Attachment metadata for media/file messages and avatar photos. The bytes
-- live in object storage (MinIO/S3); this table is the authoritative index
-- (id is the public handle, storage_key is internal and unguessable).
--
-- Files are immutable once created: no update path, no delete path in this
-- phase. Orphans (uploaded to S3 but never referenced by a message) are
-- collectable by a future GC; the row is removed if the S3 put fails.

create table files (
    id          uuid primary key default gen_random_uuid(),
    owner_id    uuid not null references users(id) on delete cascade,
    kind        text not null check (kind in ('photo', 'file')),
    name        text not null default '',
    mime        text not null default 'application/octet-stream',
    size        bigint not null check (size >= 0),
    sha256      text not null,
    width       int,
    height      int,
    storage_key text not null unique,
    created_at  timestamptz not null default now()
);

create index files_owner_idx on files (owner_id, created_at desc);

-- A file is downloadable by its owner or by any member of a conversation
-- that already contains a message referencing it. Message id sharing is
-- therefore the only gate; ids alone are unguessable UUIDs.
create or replace function file_accessible(file_id uuid, requester uuid)
returns boolean language sql stable as $$
  select exists (
    select 1 from files f
    where f.id = file_id and f.owner_id = requester
  ) or exists (
    select 1
    from messages m
    join conversation_members cm on cm.conversation_id = m.conversation_id
    where cm.user_id = requester
      and m.content @> jsonb_build_object(
        'media', jsonb_build_object('file', jsonb_build_object('id', file_id::text))
      )
      and m.deleted_at is null
  )
$$;