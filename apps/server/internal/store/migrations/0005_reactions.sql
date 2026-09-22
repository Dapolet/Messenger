-- 0005_reactions.sql
-- Emoji reactions on messages. A user holds at most one reaction per message
-- (replace-on-set semantics in the service), enforced here by the primary key.
-- Rows are keyed by message so a reaction survives soft-delete tombstones of
-- peers but is refused for deleted messages by the service. chat_id mirrors
-- the message's conversation for partition-scoped cleanup and querying.
--
-- Note: no foreign key to messages() — the messages table is partitioned and
-- a parent-id FK cannot span partitions; membership/validity is asserted in
-- the service via MessageByID.

create table message_reactions (
    message_id uuid not null,
    chat_id    uuid not null references conversations(id) on delete cascade,
    user_id    uuid not null references users(id) on delete cascade,
    emoji      text not null check (char_length(emoji) between 1 and 16),
    created_at timestamptz not null default now(),
    primary key (message_id, user_id, emoji)
);

create index message_reactions_chat_idx on message_reactions (chat_id, message_id);
create index message_reactions_user_idx on message_reactions (user_id);