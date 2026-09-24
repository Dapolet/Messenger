-- 0008_pins_forwards.sql
-- Forward markers: messages gain a nullable forwarded_from jsonb column holding
-- a wire ForwardRef (source conversation/message/seq/sender) so clients render
-- a "forwarded" chip without an extra lookup. The ALTER on the partitioned
-- parent propagates to each hash partition automatically (see 0006).
alter table messages
    add column forwarded_from jsonb;

-- Pinned messages: at most one per conversation, enforced by the primary key.
-- No foreign key to messages() — the table is partitioned and a parent-id FK
-- cannot span partitions (see 0005); message validity/deletion is asserted in
-- the service via MessageByID.
create table message_pins (
    conversation_id uuid primary key references conversations(id) on delete cascade,
    message_id      uuid not null,
    pinned_by       uuid not null references users(id) on delete cascade,
    created_at      timestamptz not null default now()
);