-- 0006_fulltext.sql
-- Full-text search over message bodies and media captions. The generated
-- column projects the two jsonb leaves we index (text.text, media.caption —
-- protojson wire form, so no case/value wrappers) into a tsvector using the
-- "simple" configuration (no stemming/dictionaries — predictable for a search
-- box that must also match inside sent emoji/URLs). A GIN index over the
-- partitioned parent propagates to each hash partition automatically.
--
-- Tombstones ("delete for everyone") keep their body but are filtered by
-- deleted_at is null in the service query, so they never surface in results.

alter table messages
    add column search_tsv tsvector generated always as (
        to_tsvector('simple', coalesce(content #>> '{text,text}', ''))
        || to_tsvector('simple', coalesce(content #>> '{media,caption}', ''))
    ) stored;

create index messages_search_tsv_idx on messages using gin (search_tsv);
