-- Refresh-token reuse window.
--
-- Refresh rotates a session's verifier, which kills the token the *previous*
-- response carried. Two tabs on one device share a single session row and race
-- that rotation, so the loser would be 401d out of a perfectly healthy session
-- when it presents the just-rotated token. Keep the displaced lookup/verifier
-- around for a short window so a concurrent refresh is treated as a benign
-- reuse and rotated forward instead of ending in a sign-out. The window is
-- bounded at rotation time, so a stolen token stops working as soon as the row
-- has rotated past it for longer than the window.
alter table auth_sessions add column previous_refresh_lookup text;
alter table auth_sessions add column previous_refresh_hash  text;
alter table auth_sessions add column previous_refresh_at    timestamptz;