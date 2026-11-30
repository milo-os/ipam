-- 009: remember how far each billing meter's usage has been emitted.
--
-- WHY
--
-- The apiserver emits public IPv4 usage in fixed windows (internal/usage).
-- Each pass emits the windows that have closed since the last one, so it has
-- to know where the last one stopped: without that, a restart would either
-- skip the windows it was down for or emit from an arbitrary start.
--
-- ONE ROW PER METER
--
-- emitted_through is the end of the last window whose events were all handed
-- to the billing collector. It is written after the window's events, so a
-- pass that dies part-way emits the window again; each event's id is derived
-- from its allocation and window, and billing drops the repeats.
--
-- No row means the meter has never been emitted. The emitter then starts at
-- the window that has just closed and never bills what was held before
-- emission was switched on.

-- +goose Up
CREATE TABLE IF NOT EXISTS ipam_usage_watermarks (
    meter           TEXT PRIMARY KEY,
    emitted_through TIMESTAMPTZ NOT NULL,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE ipam_usage_watermarks IS
    'End of the last usage window emitted to billing, per meter.';

-- +goose Down
--
-- Dropping the table forgets where emission stopped. If Up runs again the
-- emitter starts from the window that has just closed, so usage in the
-- windows between is never billed.
DROP TABLE IF EXISTS ipam_usage_watermarks;
