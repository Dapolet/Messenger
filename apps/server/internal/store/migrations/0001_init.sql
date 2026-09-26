-- Bloom: initial schema.
-- Partitioning note: messages is HASH-partitioned by conversation_id so the
-- unique (conversation_id, seq) ordering constraint is legal (partitioned
-- unique indexes must contain the partition key) and per-chat scans stay
-- inside a single partition.

create extension if not exists citext;
create extension if not exists pgcrypto;

-- users ------------------------------------------------------------------
create table users (
    id             uuid primary key default gen_random_uuid(),
    username       citext not null unique,
    display_name   text not null default '',
    bio            text not null default '',
    phone          citext unique,
    email          citext unique,
    avatar_file_id uuid,
    privacy        jsonb not null default '{"last_seen":"everyone","profile_photo":"everyone"}'::jsonb,
    created_at     timestamptz not null default now()
);

-- login_codes ------------------------------------------------------------
-- One-time codes for auth; only an HMAC of the code is ever stored.
create table login_codes (
    id          uuid primary key default gen_random_uuid(),
    destination text not null,
    kind        text not null check (kind in ('email', 'phone')),
    code_hash   text not null,
    attempts    smallint not null default 0,
    expires_at  timestamptz not null,
    consumed_at timestamptz,
    created_at  timestamptz not null default now()
);
create index login_codes_dest_idx on login_codes (destination, kind, created_at desc);
create index login_codes_open_idx on login_codes (consumed_at) where consumed_at is null;

-- auth_sessions ----------------------------------------------------------
-- Multi-device sessions. The opaque refresh token is stored twice: a plain
-- sha256 "lookup" for index lookup, and an argon2id hash as the verifier.
create table auth_sessions (
    id                   uuid primary key default gen_random_uuid(),
    user_id              uuid not null references users(id) on delete cascade,
    device_name          text not null default 'unknown',
    platform             text not null default 'unknown',
    user_agent           text not null default '',
    ip                   inet,
    refresh_token_lookup text not null unique,
    refresh_token_hash   text not null,
    status               text not null default 'active' check (status in ('active', 'revoked')),
    created_at           timestamptz not null default now(),
    last_seen_at         timestamptz not null default now(),
    expires_at           timestamptz,
    revoked_at           timestamptz
);
create index auth_sessions_user_idx on auth_sessions (user_id);

-- conversations ----------------------------------------------------------
create table conversations (
    id              uuid primary key default gen_random_uuid(),
    kind            text not null check (kind in ('direct', 'group', 'channel', 'saved')),
    title           text,
    owner_id        uuid references users(id) on delete set null,
    last_seq        bigint not null default 0,
    last_message_id uuid,
    last_message_at timestamptz not null default now(),
    created_at      timestamptz not null default now()
);

create table conversation_members (
    conversation_id     uuid not null references conversations(id) on delete cascade,
    user_id             uuid not null references users(id) on delete cascade,
    role                text not null default 'member' check (role in ('owner', 'admin', 'member')),
    last_read_seq       bigint not null default 0,
    last_delivered_seq  bigint not null default 0,
    last_read_at        timestamptz,
    muted_until         timestamptz,
    is_pinned           boolean not null default false,
    is_archived         boolean not null default false,
    notification_prefs  jsonb not null default '{}',
    created_at          timestamptz not null default now(),
    primary key (conversation_id, user_id)
);
create index conversation_members_user_idx on conversation_members (user_id);
create index conversation_members_user_order_idx on conversation_members (user_id, is_pinned, last_read_at);

-- direct_chats: canonical pair key for 1:1 conversations, makes get-or-create
-- race-safe.
create table direct_chats (
    user_a          uuid not null,
    user_b          uuid not null,
    conversation_id uuid not null references conversations(id) on delete cascade,
    primary key (user_a, user_b),
    check (user_a < user_b)
);

-- messages ---------------------------------------------------------------
create table messages (
    id                uuid not null default gen_random_uuid(),
    conversation_id   uuid not null references conversations(id) on delete cascade,
    seq               bigint not null,
    sender_id         uuid not null references users(id),
    client_message_id uuid not null,
    kind              text not null default 'text',
    content           jsonb not null default '{}',
    reply_to_seq      bigint,
    edited_at         timestamptz,
    deleted_at        timestamptz,
    created_at        timestamptz not null default now(),
    unique (conversation_id, seq)
) partition by hash (conversation_id);

create table messages_p0 partition of messages for values with (modulus 8, remainder 0);
create table messages_p1 partition of messages for values with (modulus 8, remainder 1);
create table messages_p2 partition of messages for values with (modulus 8, remainder 2);
create table messages_p3 partition of messages for values with (modulus 8, remainder 3);
create table messages_p4 partition of messages for values with (modulus 8, remainder 4);
create table messages_p5 partition of messages for values with (modulus 8, remainder 5);
create table messages_p6 partition of messages for values with (modulus 8, remainder 6);
create table messages_p7 partition of messages for values with (modulus 8, remainder 7);

create index messages_cid_id_idx on messages (conversation_id, id);

-- message_keys: idempotency for (sender_id, client_message_id). Lives outside
-- the partitioned table because that uniqueness cannot include the partition
-- key; the claim is made inside the same transaction that allocates seq.
create table message_keys (
    sender_id         uuid not null references users(id) on delete cascade,
    client_message_id uuid not null,
    conversation_id   uuid not null references conversations(id) on delete cascade,
    message_id        uuid not null,
    seq               bigint not null,
    created_at        timestamptz not null default now(),
    primary key (sender_id, client_message_id)
);

-- audit_log --------------------------------------------------------------
create table audit_log (
    id         bigint generated always as identity primary key,
    actor_id   uuid references users(id) on delete set null,
    session_id uuid,
    action     text not null,
    detail     jsonb not null default '{}',
    ip         inet,
    created_at timestamptz not null default now()
);
create index audit_log_actor_idx on audit_log (actor_id, created_at desc);
create index audit_log_session_idx on audit_log (session_id);