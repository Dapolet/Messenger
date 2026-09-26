-- 0014_saved_chats.sql
-- Per-user "Saved Messages" conversations.
--
-- A saved chat is a self-chat: the only member is the owner. It cannot live in
-- direct_chats, whose primary key is the (user_a, user_b) pair with a
-- check (user_a < user_b) that no single user can satisfy, so this table is the
-- identity key instead:
--
--   * user_id is the primary key, so a user can only ever have one saved chat.
--     The get-or-create is race-safe: a concurrent loser of the insert claims
--     nothing, discards its freshly created conversation and adopts the
--     winner's id.
--   * conversation_id is unique and references conversations(id) on delete
--     cascade, so deleting the conversation frees the slot for a fresh one.
--
-- Rows are owned by the user and disappear with the account. The conversation
-- itself is created with kind='saved' (already allowed by the 0001 check) and
-- titled 'Saved Messages'; clients localize the title, the stored value is just
-- a stable fallback.

create table saved_chats (
    user_id         uuid primary key references users(id) on delete cascade,
    conversation_id uuid not null unique references conversations(id) on delete cascade,
    created_at      timestamptz not null default now()
);

-- Serves the get-or-create lookup (primary key already covers it) and lets a
-- dropped conversation be traced back to its owner.
create index saved_chats_conversation_idx on saved_chats (conversation_id);
