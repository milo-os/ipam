// Package usage emits the usage IPAM is billed on.
//
// There is one meter, public IPv4 address-seconds: a project is charged for
// each second it holds a public IPv4 address through a bound IPClaim. Quota
// already counts those claims, but as a gauge, and a gauge bills as its latest
// value: it cannot tell an address held for ten minutes from one held all
// month. So IPAM measures the time itself and emits it as a delta that
// billing sums.
//
// The emitter runs as its own process, `ipam usage-emitter`, not in the
// apiserver. It reads the database and needs nothing else from IPAM.
//
// # Windows
//
// Time is cut into fixed windows aligned to the clock. Once a window has
// closed, a pass reads the addresses held now and, for each one held before
// the window closed, records the seconds of the window it was held for.
//
// # Activation
//
// The first pass an environment ever runs records the instant as the meter's
// activation and emits nothing. No event counts time before it, so switching
// emission on never bills what was held before anyone agreed to meter it.
//
// # What is not billed
//
// A pass reads what is held when it runs. It keeps no history of released
// addresses, so an address released before the pass that would have reported
// it is missing from that pass, and its unreported time is never billed:
//
//   - In steady state that is the window the address was released in, plus
//     the seconds until the next pass: under ten minutes of one address.
//   - After an outage of the emitter it is every window since the last one
//     emitted, for each address released during the outage. An address held
//     for the first eleven hours of a twelve-hour outage loses all eleven.
//   - Windows more than maxCatchUp behind are given up on for every address.
//
// The loss is always in the customer's favour and is bounded by the outage,
// which ipam_usage_emitted_through_timestamp_seconds shows. Billing it exactly
// needs a record of each release, written in the allocation's transaction.
//
// # Exactly once
//
// One replica is enough. If more than one runs, during a rollout or by
// mistake, a Postgres advisory lock gives each pass to one of them. A
// watermark row records the last window emitted and is written
// after the window's events. A pass that fails part-way emits its window
// again, and each event's id is derived from its allocation and window, so
// billing drops the repeats.
package usage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.miloapis.com/billing/emission"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"

	"go.miloapis.com/ipam/internal/metrics"
)

const (
	// PublicIPv4AddressSeconds is the meter's name, as declared in
	// config/components/service-catalog-public-ipv4.
	PublicIPv4AddressSeconds = "ipam.miloapis.com/public-ipv4/address-seconds"

	// Window is the length of one usage window. Event ids are derived from a
	// window's start, so changing it while the emitter is running in an
	// environment can bill the windows around the change twice.
	Window = 5 * time.Minute

	// maxCatchUp is the most closed windows one pass emits. An emitter that
	// was down for longer bills only the last maxCatchUp windows: the read is
	// of what is held now, and the further back it reaches the more released
	// addresses it misses.
	maxCatchUp = 24 * time.Hour / Window

	// pollInterval is how often the loop looks for a closed window.
	pollInterval = 15 * time.Second

	// source names this emitter in each event.
	source = "//ipam.miloapis.com/usage/public-ipv4"

	// lockKey is the pg_try_advisory_lock key one pass is taken under. It
	// spells "ipam_use"; the retention sweeper holds "ipam_rsw".
	lockKey int64 = 0x6970616d5f757365
)

// Emitter emits public IPv4 usage. Build one with NewEmitter.
type Emitter struct {
	db       *pgxpool.Pool
	recorder emission.Recorder
	// now reads the clock windows are cut on. It is the database's, which is
	// the clock allocations are stamped with.
	now func(ctx context.Context) (time.Time, error)
}

// NewEmitter returns an emitter that reads allocations from db and hands
// usage events to recorder.
func NewEmitter(db *pgxpool.Pool, recorder emission.Recorder) *Emitter {
	e := &Emitter{db: db, recorder: recorder}
	e.now = func(ctx context.Context) (time.Time, error) {
		var t time.Time
		err := db.QueryRow(ctx, `SELECT now()`).Scan(&t)
		return t, err
	}
	return e
}

// Result is what one pass did.
type Result struct {
	// Ran is whether this replica held the lock and looked for windows.
	Ran bool
	// Windows is the windows emitted in full.
	Windows int
	// Events is the usage events recorded.
	Events int
	// Skipped is closed windows given up on because the emitter was further
	// behind than maxCatchUp.
	Skipped int
}

// Run emits until ctx is done. A pass that fails is logged and counted, and
// the next one starts from the same window.
func (e *Emitter) Run(ctx context.Context) {
	klog.InfoS("Usage emitter started", "meter", PublicIPv4AddressSeconds, "window", Window.String())
	for {
		e.safePass(ctx)
		select {
		case <-ctx.Done():
			klog.InfoS("Usage emitter stopped")
			return
		case <-time.After(pollInterval):
		}
	}
}

// safePass runs one pass and keeps a panic in it from ending the loop: the
// next pass retries the same window, which a restart would do no sooner.
func (e *Emitter) safePass(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			metrics.UsagePassErrors.Inc()
			klog.ErrorS(fmt.Errorf("%v", r), "Usage emission pass panicked; the next pass retries from the same window")
		}
	}()
	passCtx, cancel := context.WithTimeout(ctx, Window)
	defer cancel()
	if _, err := e.Pass(passCtx); err != nil && ctx.Err() == nil {
		klog.ErrorS(err, "Usage emission pass failed; the next pass retries from the same window")
	}
}

// Pass emits every window that has closed since the last one emitted.
func (e *Emitter) Pass(ctx context.Context) (res Result, err error) {
	defer func() {
		if err != nil {
			metrics.UsagePassErrors.Inc()
		}
	}()

	conn, err := e.db.Acquire(ctx)
	if err != nil {
		return res, fmt.Errorf("acquire a connection for the usage lock: %w", err)
	}
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, lockKey).Scan(&locked); err != nil {
		conn.Release()
		return res, fmt.Errorf("take the usage lock: %w", err)
	}
	if !locked {
		conn.Release()
		return res, nil
	}
	defer releaseLock(conn)
	res.Ran = true

	now, err := e.now(ctx)
	if err != nil {
		return res, fmt.Errorf("read the clock: %w", err)
	}
	closed := now.UTC().Truncate(Window)

	from, activeFrom, err := e.watermark(ctx, conn)
	if errors.Is(err, pgx.ErrNoRows) {
		// Never emitted. Record now as the activation and emit nothing: the
		// first window billed is the one now open, and only from this instant.
		if _, err := conn.Exec(ctx,
			`INSERT INTO ipam_usage_watermarks (meter, emitted_through, active_from) VALUES ($1, $2, $3)`,
			PublicIPv4AddressSeconds, closed, now.UTC()); err != nil {
			return res, fmt.Errorf("record the usage activation: %w", err)
		}
		klog.InfoS("Usage emission activated; nothing held before now is billed",
			"meter", PublicIPv4AddressSeconds, "activeFrom", now.UTC())
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("read the usage watermark: %w", err)
	}

	if earliest := closed.Add(-time.Duration(maxCatchUp) * Window); from.Before(earliest) {
		res.Skipped = int(earliest.Sub(from) / Window)
		metrics.UsageWindowsSkipped.Add(float64(res.Skipped))
		klog.ErrorS(nil, "Usage emitter is too far behind; the skipped windows are not billed",
			"meter", PublicIPv4AddressSeconds, "emittedThrough", from, "resumingFrom", earliest, "windowsSkipped", res.Skipped)
		from = earliest
	}

	for start := from; start.Before(closed); start = start.Add(Window) {
		end := start.Add(Window)
		// The lock is the session's. If the session is gone another replica
		// may hold it, and carrying on would emit alongside that replica.
		if _, err := conn.Exec(ctx, `SELECT 1`); err != nil {
			return res, fmt.Errorf("lost the usage lock's session: %w", err)
		}
		n, err := e.emitWindow(ctx, conn, start, end, activeFrom)
		res.Events += n
		if err != nil {
			return res, fmt.Errorf("emit the window starting %s: %w", start.Format(time.RFC3339), err)
		}
		if _, err := conn.Exec(ctx,
			`UPDATE ipam_usage_watermarks SET emitted_through = $2, updated_at = NOW() WHERE meter = $1`,
			PublicIPv4AddressSeconds, end); err != nil {
			return res, fmt.Errorf("record the usage watermark: %w", err)
		}
		res.Windows++
		metrics.UsageEmittedThrough.Set(float64(end.Unix()))
	}
	return res, nil
}

// watermark reads the end of the last window emitted and the instant emission
// was switched on, or pgx.ErrNoRows when it never has been.
func (e *Emitter) watermark(ctx context.Context, conn *pgxpool.Conn) (through, activeFrom time.Time, err error) {
	err = conn.QueryRow(ctx,
		`SELECT emitted_through, active_from FROM ipam_usage_watermarks WHERE meter = $1`,
		PublicIPv4AddressSeconds).Scan(&through, &activeFrom)
	return through.UTC(), activeFrom.UTC(), err
}

// holding is one public IPv4 allocation bound to a claim.
type holding struct {
	id        int64
	project   string
	namespace string
	name      string
	uid       string
	heldFrom  time.Time
	prefixLen int
}

// heldQuery reads the public IPv4 allocations bound to a project's claim and
// held before the window closed ($1).
//
// An allocation retained with no claim is not billed: quota does not count it
// either, and its lease bounds how long it can be kept.
//
// held_from is the later of the allocation and the claim, because a recreated
// claim takes a retained address back without a new allocation, and the time
// it was retained for is not billed.
//
// address_scope is what the address was handed out as. Rows written before it
// was recorded (migration 007) have none, and fall back to the claim's own
// spec.addressScope, which is the field quota counts by.
const heldQuery = `
SELECT a.id, a.owner_project, o.namespace, o.name,
       COALESCE(ipam_data_to_jsonb(o.data) -> 'metadata' ->> 'uid', ''),
       GREATEST(a.allocated_at, o.created_at) AS held_from,
       masklen(a.allocated_cidr)
  FROM ipam_cidr_allocations a
  JOIN ipam_objects o ON o.key = a.claim_key
 WHERE a.purpose = 'Claim'
   AND a.ip_family = 'IPv4'
   AND a.owner_project <> ''
   AND COALESCE(NULLIF(a.address_scope, ''),
                ipam_data_to_jsonb(o.data) -> 'spec' ->> 'addressScope') = 'Public'
   AND GREATEST(a.allocated_at, o.created_at) < $1
 ORDER BY a.id`

// emitWindow records the usage of one window and returns how many events it
// recorded. It stops at the first event the collector does not take, so the
// window's watermark is not written and the whole window is emitted again.
func (e *Emitter) emitWindow(ctx context.Context, conn *pgxpool.Conn, start, end, activeFrom time.Time) (int, error) {
	rows, err := conn.Query(ctx, heldQuery, end)
	if err != nil {
		return 0, fmt.Errorf("read held addresses: %w", err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (holding, error) {
		var h holding
		err := row.Scan(&h.id, &h.project, &h.namespace, &h.name, &h.uid, &h.heldFrom, &h.prefixLen)
		return h, err
	})
	if err != nil {
		return 0, fmt.Errorf("read held addresses: %w", err)
	}

	recorded := 0
	for _, h := range held {
		ev, ok := eventFor(h, start, end, activeFrom)
		if !ok {
			continue
		}
		if err := e.recorder.Record(ctx, ev); err != nil {
			metrics.UsageEvents.WithLabelValues("error").Inc()
			return recorded, fmt.Errorf("record usage for claim %s/%s in project %s: %w", h.namespace, h.name, h.project, err)
		}
		metrics.UsageEvents.WithLabelValues("recorded").Inc()
		recorded++
	}
	return recorded, nil
}

// eventFor is the usage event for one holding in the window [start, end), or
// false when it held nothing for a whole second of it. Time before activeFrom,
// when emission was switched on, is never counted.
func eventFor(h holding, start, end, activeFrom time.Time) (emission.UsageEvent, bool) {
	from := start
	if h.heldFrom.After(from) {
		from = h.heldFrom
	}
	if activeFrom.After(from) {
		from = activeFrom
	}
	seconds := int64(end.Sub(from) / time.Second)
	if seconds <= 0 {
		return emission.UsageEvent{}, false
	}
	return emission.UsageEvent{
		IdempotencyKey: fmt.Sprintf("%s/%d/%d", PublicIPv4AddressSeconds, h.id, start.Unix()),
		Meter:          PublicIPv4AddressSeconds,
		Project:        emission.ProjectRef{Name: h.project},
		Source:         source,
		Quantity:       seconds * addresses(h.prefixLen),
		Resource: &emission.ResourceRef{
			Group:     "ipam.miloapis.com",
			Kind:      "IPClaim",
			Namespace: h.namespace,
			Name:      h.name,
			UID:       types.UID(h.uid),
		},
		// Stamped inside the window, not at its end: the last window of a
		// month ends on the first instant of the next, and would be billed
		// there.
		OccurredAt: from.UTC(),
	}, true
}

// addresses is how many IPv4 addresses a prefix of this length holds. A claim
// is usually one address (/32), but may hold a prefix, and is billed for every
// address in it.
func addresses(prefixLen int) int64 {
	if prefixLen < 0 || prefixLen > 32 {
		return 1
	}
	return int64(1) << (32 - prefixLen)
}

// releaseLock lets go of the pass's advisory lock. If that fails the session
// is closed rather than returned to the pool still holding it, which would
// stop every replica from emitting until the connection was recycled.
func releaseLock(conn *pgxpool.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, lockKey); err != nil {
		klog.ErrorS(err, "Could not release the usage lock; closing its session")
		_ = conn.Conn().Close(ctx)
	}
	conn.Release()
}
