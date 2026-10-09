-- 0022_bots.sql
-- Bot accounts: a users row flagged is_bot, plus the credentials and delivery
-- settings that only bots have.
--
-- A bot is deliberately not a separate kind of principal. It is an ordinary user
-- row that happens to be flagged, which means it can be a conversation member and
-- can speak through the same messages pipeline as anyone else — so every property
-- that already holds for a user's messages (search, receipts, edit, delete,
-- realtime fan-out) holds for a bot's without any of it being reimplemented.
--
-- The two-column token scheme is the one auth_sessions already uses: a fast
-- deterministic sha256 "lookup" that indexes the row, and a slow argon2id
-- verifier that is what actually gets checked. A bare digest is fine as a lookup
-- key and wrong as a credential, because it is fast enough to brute-force
-- anything weaker; carrying both means the indexed path stays an indexed
-- equality and the credential check stays expensive.

alter table users add column is_bot boolean not null default false;

-- Nothing in the application reads this index; is_bot is a display and
-- filtering flag. It exists so "all the bot accounts" is a bounded scan
-- rather than a full users scan, which is what the picker and any future
-- moderation surface will ask for.
create index users_is_bot_idx on users (is_bot) where is_bot;

create table bots (
    -- The bot's own users row, and simultaneously its primary key: a bot cannot
    -- exist without a user identity, and deleting the user deletes the bot.
    user_id             uuid primary key references users(id) on delete cascade,
    -- The human who created it. Separate from user_id because a bot is a
    -- member of conversations its owner is not in, and ownership is what
    -- authorises rotating a token or reading a webhook URL.
    owner_user_id       uuid not null references users(id) on delete cascade,
    token_lookup        text not null unique,
    token_hash          text not null,
    webhook_url         text,
    -- Only the digest of the webhook path secret is stored, for the same reason
    -- invite links store only sha256: the secret is the credential, so it is
    -- never recoverable from the database.
    webhook_secret_hash bytea,
    created_at          timestamptz not null default now()
);

create index bots_owner_idx on bots (owner_user_id);

-- Membership rows for a bot must be accompanied by an explicit can_post grant,
-- and that is the whole reason bots cannot be added by the ordinary member
-- endpoints. perms.kindMinRole floors CanPost at RoleAdmin for channels
-- (perms/perms.go), so a bot added to a channel as a member holds nothing and
-- fails silently: it works in direct and group chats, so the installation looks
-- fine until someone tries it in the channel. Writing the grant on the way in
-- means the failure cannot be reached by the normal path. The grant is
-- unconditional rather than branched on the conversation kind because granting a
-- permission the role already holds is a no-op in perms.Effective — one code path
-- is worth more here than skipping a redundant row.
--
-- A database-level guarantee is attempted as well, so that a future code path
-- cannot add a bot membership without the grant. It is NOT relied upon: the
-- trigger below only fires on conversations that already exist, and the
-- application must still write the grant. It exists to make the omission loud.
create or replace function bot_membership_requires_can_post() returns trigger
language plpgsql as $$
declare
  target_is_bot boolean;
  target_kind   text;
begin
  select is_bot into target_is_bot from users where id = new.user_id;
  if not coalesce(target_is_bot, false) then
    return new;
  end if;
  select kind into target_kind from conversations where id = new.conversation_id;
  -- Only channels floor CanPost, and the grant is only *needed* there; the
  -- application writes it everywhere, so this trigger stays quiet unless the
  -- conversation kind is one where the floor exists.
  if target_kind is distinct from 'channel' then
    return new;
  end if;
  if not exists (
    select 1 from conversation_member_permissions p
    where p.conversation_id = new.conversation_id
      and p.user_id = new.user_id
      and 'can_post' = any(p.grant_perms)
  ) then
    raise exception 'bot % must be granted can_post before joining %',
      new.user_id, new.conversation_id
      using errcode = 'check_violation';
  end if;
  return new;
end;
$$;

-- Deferred: the application inserts the membership and the grant in one
-- transaction, and at the end of that transaction the grant is visible. An
-- immediate check would fire before the grant existed.
create constraint trigger conversation_members_bot_can_post
    after insert or update of user_id on conversation_members
    deferrable initially deferred
    for each row execute function bot_membership_requires_can_post();

-- A conversation that already contains a bot, and then gains a can_post revoke
-- for that bot, would leave the bot silent with no error anywhere — the exact
-- failure the constraint above exists to prevent, reached by the back door.
-- Revoking can_post from a bot is refused for the same reason it is required.
create or replace function refuse_can_post_revoke_from_bot() returns trigger
language plpgsql as $$
begin
  -- Deleting the override row is the same silence by another route: the grant
  -- falls back to the conversation default, and no role default includes
  -- can_post in a channel, which is exactly why bots have to be granted it
  -- explicitly. Refused while the bot is still a member; the supported way to
  -- take the grant away is to remove the bot, which drops the membership first
  -- and so never trips this.
  if tg_op = 'DELETE' then
    if exists (
      select 1
      from conversation_members cm
      join users u on u.id = cm.user_id and u.is_bot
      where cm.conversation_id = old.conversation_id and cm.user_id = old.user_id
    ) then
      raise exception
        'can_post override for bot % cannot be deleted while it is a member; remove the bot instead',
        old.user_id using errcode = 'check_violation';
    end if;
    return old;
  end if;

  if new.user_id is distinct from old.user_id then
    return new;
  end if;
  if not exists (select 1 from users where id = new.user_id and is_bot) then
    return new;
  end if;

  -- Grant withdrawn.
  if 'can_post' = any(old.grant_perms) and not ('can_post' = any(new.grant_perms)) then
    raise exception 'can_post cannot be revoked from bot %; it would be left silent',
      new.user_id using errcode = 'check_violation';
  end if;

  -- Grant left in place but a matching revoke introduced. Revoke wins in
  -- Effective, so this silences the bot while every check that the grant exists
  -- still passes — the back door the trigger above exists to close, reached
  -- without ever touching grant_perms.
  if not ('can_post' = any(old.revoke_perms)) and ('can_post' = any(new.revoke_perms)) then
    raise exception 'can_post cannot be revoked from bot %; it would be left silent',
      new.user_id using errcode = 'check_violation';
  end if;

  return new;
end;
$$;

drop trigger if exists conversation_member_permissions_bot_can_post
    on conversation_member_permissions;

create trigger conversation_member_permissions_bot_can_post
    before update or delete on conversation_member_permissions
    for each row execute function refuse_can_post_revoke_from_bot();
