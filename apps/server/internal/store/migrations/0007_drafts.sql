-- Morse: per-chat drafts on conversation_members.
-- The draft belongs to a single (conversation_id, user_id) row, so it is
-- naturally scoped per member and survives device switches (the chat-list DTO
-- carries it). draft_updated_at is informational for future multi-device
-- merge/upload-from-phone work.

alter table conversation_members
    add column draft           text not null default '',
    add column draft_updated_at timestamptz;