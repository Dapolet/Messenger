-- 0009_files_thumbs.sql
-- Photo pipeline: the client downscales/compresses images and uploads a small
-- JPEG preview alongside the display version. `files.thumbnail_of` on a photo
-- row points at its self-uploaded preview (kind 'thumb'); a thumb row can never
-- be sent as message media on its own.
--
-- file_accessible is extended so the preview downloads whenever its parent
-- photo is already shared in a conversation the requester belongs to.

alter table files drop constraint files_kind_check;
alter table files add constraint files_kind_check check (kind in ('photo', 'file', 'thumb'));

alter table files add column thumbnail_of uuid references files(id);

-- Extends 0004's file_accessible (owner + avatar privacy + media sharing) so a
-- preview downloads whenever its parent photo is already shared in a
-- conversation the requester belongs to. A thumb row's membership in a
-- conversation message is never checked directly.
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
      and m.content @> jsonb_build_object(
        'media', jsonb_build_object('file', jsonb_build_object('id', file_id::text))
      )
      and m.deleted_at is null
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