-- 0004_avatar_contacts.sql
-- A user's avatar is a files row referenced by users.avatar_file_id. Once set,
-- the photo must be downloadable by who the profile allows: the owner always,
-- everyone when profile_photo = 'everyone', direct-chat peers only when
-- 'contacts', and nobody else when 'nobody'. Clearing the avatar (the
-- reference going null) revokes all peer access. This widens the download gate
-- without requiring a message to share the photo.

create or replace function file_accessible(file_id uuid, requester uuid)
returns boolean language sql stable as $$
  select exists (
    select 1 from files f
    where f.id = file_id and (
      f.owner_id = requester
      or exists (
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
  )
$$;

-- Contacts: every distinct user sharing a direct 1:1 conversation with me,
-- ordered by display name. This is the phase-2 contact model (peers only; a
-- phonebook/address-book import can layer on later). Columns mirror
-- store.userColumns so the Go scanner can reuse scanUser; privacy is omitted
-- for non-self profiles.
create or replace function list_contacts(requester uuid)
returns table (
  id text, username text, display_name text, bio text,
  phone text, email text, avatar_file_id text, privacy jsonb, created_at timestamptz
) language sql stable as $$
  select u.id::text, u.username::text, u.display_name, u.bio,
         u.phone::text, u.email::text, u.avatar_file_id::text,
         null::jsonb, u.created_at
  from conversation_members me
  join conversation_members peer on peer.conversation_id = me.conversation_id
  join conversations cv on cv.id = me.conversation_id
  join users u on u.id = peer.user_id
  where me.user_id = requester
    and peer.user_id <> requester
    and cv.kind = 'direct'
  order by lower(u.display_name), u.username
$$;