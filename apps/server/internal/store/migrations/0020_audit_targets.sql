-- 0020_audit_targets.sql
-- The audit log's subject columns, and the indexes the read path needs.
--
-- Until now the thing an event was *about* lived only inside the detail jsonb,
-- or nowhere at all: SetMemberPerms wrote {} because the grant was the event and
-- the member it was granted to was an implementation detail of the call. That
-- makes the one question this log most needs to answer -- "what has been done to
-- this chat, and by whom" -- a full scan of untyped JSON, and unanswerable
-- whenever the writer left the subject out. target_kind / target_id make the
-- subject a column, so the audit view can filter on it and the database can
-- index it.
--
-- target_id is text, not uuid, and that is deliberate. Most subjects are uuid, but
-- push.subscribe's subject is an arbitrary https endpoint with a query string, and
-- auth.code.requested's is a phone number or an email address. A uuid column
-- would have made those two event families unrepresentable, which is how a log
-- ends up with holes exactly where reading it is hardest.
--
-- Both columns are nullable. Plenty of events have no subject: auth.login acts on
-- the caller's own account, and a failed code verification is about a credential
-- rather than a thing in the database.
--
-- The indexes are for the three questions an operator actually asks, in the shape
-- an admin UI asks them:
--
--   * newest first, unfiltered   -> created_at_idx
--   * every event of one kind    -> action_idx
--   * everything about one thing -> target_idx
--
-- created_at_idx exists because the two indexes from 0001 both lead with a uuid
-- (actor_id, session_id). Nothing could serve "the last hour of everything", which
-- is the query an incident starts from, so that one was a sequential scan over
-- the whole table no matter how new it was.
--
-- This migration deliberately does not change actor_id's ON DELETE SET NULL (from
-- 0001). Detaching rather than nulling a deleted user has real retention
-- consequences, and that is a decision to make on purpose rather than as a side
-- effect of adding two columns.

alter table audit_log
    add column target_kind text,
    add column target_id   text;

-- The default admin query: newest first across everything.
create index audit_log_created_at_idx on audit_log (created_at desc, id desc);

-- "Show me every permission grant" / "every login", scoped to one action.
create index audit_log_action_idx on audit_log (action, created_at desc, id desc);

-- "Everything that ever happened to this chat", which is the question a member
-- or a moderator asks and the one the subject columns exist to answer.
create index audit_log_target_idx on audit_log (target_kind, target_id, created_at desc, id desc);
