-- 0018_round_video.sql
-- Round video messages: teach file_accessible about the new `video` content
-- shape, and widen the full-text index to attachment names.
--
-- 1. file_accessible (last redefined by 0011) enumerates the message content
--    shapes that can carry a file. Round video added an eighth oneof variant, so
--    without this a video sent by a peer would 403 on download even though the
--    recipient is a member of the conversation holding it.
--
--    The thumbnail-parent clause needs the same treatment, and this is the part
--    that is easy to miss: it matches only `media` content today, so a poster
--    frame would stay unreachable for the recipient even after the video itself
--    became fetchable. Both the `video` shape and its own parent lookup are
--    added below.
--
-- 2. search_tsv (0006, extended in 0011) covered message text, media captions
--    and poll questions — but not the attachment's own name. A photo sent
--    without a caption, a document, a voice clip or a video were therefore
--    unsearchable by name, which made the global search endpoint's `file` /
--    `voice` / `sticker` kind filters permanently return nothing. Attachment
--    names are bounded at 255 chars by files.sanitizeName, so projecting them
--    into the tsvector cannot blow it up.
--
--    The generated column cannot be altered in place, so the column and its GIN
--    index are dropped and rebuilt, following the pattern 0011 established. On
--    this hash-partitioned table that is a full rewrite of messages; expect it
--    to be the slowest migration in the set on a large deployment.

-- Replaces 0011's file_accessible with one that also covers video clips and
-- video poster frames. The four message-shape checks and the two thumbnail
-- parent shapes are the complete set of ways a file can be referenced by a
-- message, so any future content variant has to be added here too.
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
      )
    join conversation_members cm on cm.conversation_id = m.conversation_id
    where parent.thumbnail_of = file_id
      and file_id in (select id from files where kind = 'thumb')
      and cm.user_id = requester
  )
$$;

-- search_tsv rebuilt with attachment names alongside the existing leaves. The
-- poll path nests twice ('poll','poll','question') because protojson wraps the
-- oneof key 'poll' around PollContent.poll; the attachment leaves nest once
-- under their own oneof key, e.g. {"media":{"file":{"name":"…"}}}.
--
-- The name leaves are wrapped in regexp_replace because the 'simple' config
-- does not split a filename: to_tsvector('simple', 'harbour-cam.webm') yields
-- the single lexeme 'harbour-cam.webm', so a search for "harbour" would never
-- match it. Collapsing every run of non-alphanumerics to a space first makes
-- the filename index as three separate lexemes.
--
-- Only the name leaves are normalized. Prose leaves (text, captions, poll
-- questions) are already whitespace-separated, and rewriting them would change
-- results for every existing row — out of scope here, but note it as the next
-- thing to consider if searching for a term inside a URL or a mention proves
-- too strict.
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
) stored;
create index messages_search_tsv_idx on messages using gin (search_tsv);
