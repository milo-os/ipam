-- 009: remember how far each billing meter's usage has been emitted.
--
-- WHY
--
-- The usage emitter sends public IPv4 usage in fixed windows (internal/usage).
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
-- active_from is the instant emission was first switched on. Nothing held
-- before it is ever billed: the emitter's first pass writes the row and emits
-- nothing, and every later event counts time from active_from at the earliest.
-- Without it, switching emission on part-way through a window would bill the
-- part of that window, or the whole of the one before, that nobody had agreed
-- to meter.
--
-- No row means the meter has never been emitted.

-- +goose Up
CREATE TABLE IF NOT EXISTS ipam_usage_watermarks (
    meter           TEXT PRIMARY KEY,
    emitted_through TIMESTAMPTZ NOT NULL,
    active_from     TIMESTAMPTZ NOT NULL,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE ipam_usage_watermarks IS
    'Per billing meter: when usage emission was switched on, and the end of '
    'the last usage window emitted.';

-- +goose Down
--
-- Dropping the table forgets where emission stopped. If Up runs again the
-- emitter activates afresh at that moment, so usage between the last window
-- emitted and then is never billed.
DROP TABLE IF EXISTS ipam_usage_watermarks;
