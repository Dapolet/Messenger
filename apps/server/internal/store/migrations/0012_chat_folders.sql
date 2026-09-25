-- 0012_chat_folders.sql
-- User-defined chat folders with filters.
--
-- 1. chat_folders is a per-user directory of named folders. Membership is not
--    materialized: a folder stores a `filter` jsonb and its chats are derived
--    at read time from the user's conversations (archived chats are never
--    shown inside folders, exclusions always win over inclusions, and
--    unread_only keeps only conversations with unread messages). position
--    orders the folder tab bar (All first, then folders by position).
--
-- 2. Every query is scoped by user_id; rows are owned by the user and are
--    deleted with the account via cascade. chat_id lists in filters are
--    validated against the user's memberships at write time by the service.

create table chat_folders (
    id         uuid primary key default gen_random_uuid(),
    user_id    uuid not null references users(id) on delete cascade,
    name       text not null check (char_length(btrim(name)) between 1 and 64),
    filter     jsonb not null default '{}'::jsonb,
    position   int not null default 0,
    created_at timestamptz not null default now(),
    updated_at timestamptz not null default now()
);

create index chat_folders_user_idx on chat_folders (user_id, position);