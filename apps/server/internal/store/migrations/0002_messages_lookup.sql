-- 0002_messages_lookup.sql
-- Helper functions for read-receipt aggregation are intentionally omitted for
-- now; Phase 1 computes everything from last_read_seq / last_delivered_seq on
-- the members row. This migration exists to give future ALTERs a stable slot.

-- Used by the worker in later phases; placeholder function may be dropped
-- freely.
create or replace function messages_ok() returns boolean language sql stable as
$$ select true $$;