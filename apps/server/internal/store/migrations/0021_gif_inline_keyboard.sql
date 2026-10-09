-- 0021_gif_inline_keyboard.sql
-- The two new message-content arms (bloom.proto: GifContent, InlineKeyboardContent)
-- and the SQL that has to learn about them.
--
-- Both changes here are the same shape of mistake: a database function enumerates
-- the set of content shapes, and a new shape that is not added to the enumeration
-- is not rejected -- it is simply invisible. Nothing errors. The file is owned by
-- a real uploader, so the *fail-safe* direction is to under-report and the message
-- is undeliverable; but the *fail-dangerous* direction is the thumbnail parent
-- check, where under-reporting a parent makes a thumb unreachable while a future
-- over-broad rewrite of the same function would hand out files the requester has
-- no claim on. Both are silent, which is why the enumeration is spelled out in
-- full below rather than derived.
--
-- Inline keyboards are deliberately absent from this migration. A KeyboardButton
-- carries `text` and `callback_data` and no file id, so an inline keyboard adds no
-- way for a file to be referenced and there is nothing here to teach. That is the
-- reason it is worth saying out loud: the shape that *could* have leaked is the
-- one that does not carry a file.

-- ---------------------------------------------------------------------------
-- file_accessible: teach the GIF shapes.
--
-- Replaces 0018's definition. Two new shapes, one direct and one a parent:
--
--   1. gif.file        -- the animated file itself, exactly like video.file.
--   2. gif.file in the parent list -- so a GIF's own generated thumbnail is
--      reachable by the same rule as every other attachment's.
--
-- There is deliberately no third clause. A GIF's still frame is not named by the
-- message: it rides on File.thumbnail_file_id and is linked with the same
-- LinkThumbnail call video uses, so the existing parent check below already
-- reaches it. An earlier draft of GifContent carried a poster_file_id, which
-- would have needed its own direct check here -- and could not have worked,
-- because files.Resolve refuses to resolve a thumbnail as message media, so a
-- poster referenced that way could never be stored. Reusing thumbnail_file_id
-- keeps one source of truth for the still and reuses the access rule that
-- video posters already pass.
--
-- The rest of the function is 0018's body verbatim. Rewriting it wholesale would
-- make this migration's diff unreadable against the one it supersedes, and the
-- only intended difference is the two clauses above.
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
        or m.content @> jsonb_build_object(
          'video', jsonb_build_object('file', jsonb_build_object('id', file_id::text))
        )
        -- 0021: the GIF itself.
        or m.content @> jsonb_build_object(
          'gif', jsonb_build_object('file', jsonb_build_object('id', file_id::text))
        )
      )
  ) or exists (
    select 1
    from files parent
    join messages m on m.deleted_at is null
      and (
        m.content @> jsonb_build_object(
          'media', jsonb_build_object('file', jsonb_build_object('id', parent.id::text))
        )
        or m.content @> jsonb_build_object(
          'sticker', jsonb_build_object('file', jsonb_build_object('id', parent.id::text))
        )
        or m.content @> jsonb_build_object(
          'voice', jsonb_build_object('file', jsonb_build_object('id', parent.id::text))
        )
        or m.content @> jsonb_build_object(
          'video', jsonb_build_object('file', jsonb_build_object('id', parent.id::text))
        )
        -- 0021: a GIF's own generated thumbnail.
        or m.content @> jsonb_build_object(
          'gif', jsonb_build_object('file', jsonb_build_object('id', parent.id::text))
        )
      )
    join conversation_members cm on cm.conversation_id = m.conversation_id
    where parent.thumbnail_of = file_id
      and file_id in (select id from files where kind = 'thumb')
      and cm.user_id = requester
  )
$$;

-- ---------------------------------------------------------------------------
-- search_tsv: the GIF's filename.
--
-- Same argument as 0018 made for video: a GIF sent without a caption would
-- otherwise be unsearchable by name, and the global search endpoint's kind
-- filter for it would return nothing forever. A generated column cannot be
-- altered in place, so this is the drop-and-readd that 0018 also used.
drop index if exists messages_search_tsv_idx;
alter table messages drop column search_tsv;
alter table messages add column search_tsv tsvector generated always as (
    to_tsvector('simple', coalesce(content #>> '{text,text}', ''))
    || to_tsvector('simple', coalesce(content #>> '{media,caption}', ''))
    || to_tsvector('simple', coalesce(content #>> '{poll,poll,question}', ''))
    || to_tsvector('simple', regexp_replace(coalesce(content #>> '{media,file,name}', ''), '[^[:alnum:]]+', ' ', 'g'))
    || to_tsvector('simple', regexp_replace(coalesce(content #>> '{voice,file,name}', ''), '[^[:alnum:]]+', ' ', 'g'))
    || to_tsvector('simple', regexp_replace(coalesce(content #>> '{sticker,file,name}', ''), '[^[:alnum:]]+', ' ', 'g'))
    || to_tsvector('simple', regexp_replace(coalesce(content #>> '{video,file,name}', ''), '[^[:alnum:]]+', ' ', 'g'))
    -- 0021: the GIF's filename, on the same terms as the four above.
    || to_tsvector('simple', regexp_replace(coalesce(content #>> '{gif,file,name}', ''), '[^[:alnum:]]+', ' ', 'g'))
) stored;
create index messages_search_tsv_idx on messages using gin (search_tsv);
