-- 0010_sessions_device_id.sql
-- Sessions carry a stable installation-scoped id minted by the client, so
-- logging back in from the same device reuses (rotates) the existing active
-- session instead of stacking duplicate rows in the Devices list. Distinct
-- ids still open distinct sessions, preserving multi-device logout.

alter table auth_sessions add column device_id text;

create index auth_sessions_device_idx
    on auth_sessions (user_id, device_id)
    where status = 'active';