package usage

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.miloapis.com/billing/emission"

	"go.miloapis.com/ipam/internal/testdb"
)

func TestMain(m *testing.M) { testdb.TestMain(m) }

// clock is a fixed instant 90 seconds into a window, so the window that has
// just closed is [windowStart, windowEnd).
var (
	windowEnd   = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	windowStart = windowEnd.Add(-Window)
	clock       = windowEnd.Add(90 * time.Second)
)

// fakeRecorder keeps what it is given, and fails from the failAt-th event on
// when failAt is set.
type fakeRecorder struct {
	events []emission.UsageEvent
	failAt int
	calls  int
}

func (r *fakeRecorder) Record(_ context.Context, ev emission.UsageEvent) error {
	r.calls++
	if r.failAt > 0 && r.calls >= r.failAt {
		return errors.New("collector unreachable")
	}
	r.events = append(r.events, ev)
	return nil
}

func newTestEmitter(db *pgxpool.Pool, rec emission.Recorder, now time.Time) *Emitter {
	e := NewEmitter(db, rec)
	e.now = func(context.Context) (time.Time, error) { return now, nil }
	return e
}

const poolKey = "project/platform/ipam.miloapis.com/ippools/public-v4"

func seedPool(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	if _, err := db.Exec(context.Background(),
		`INSERT INTO ipam_objects (key, kind, name, data) VALUES ($1, 'IPPool', 'public-v4', $2)`,
		poolKey, []byte(`{"kind":"IPPool","metadata":{"name":"public-v4"}}`)); err != nil {
		t.Fatalf("seed pool: %v", err)
	}
}

// held is one allocation to seed. Zero values give a public IPv4 /32 bound to
// a claim in project "acme", held since long before the window.
type held struct {
	name      string
	project   string
	cidr      string
	family    string
	rowScope  *string // address_scope on the allocation; nil is "not recorded"
	specScope string  // spec.addressScope on the claim
	since     time.Time
	claimMade time.Time
	retained  bool // no claim bound
	purpose   string
}

func str(s string) *string { return &s }

var seq int

func seed(t *testing.T, db *pgxpool.Pool, h held) {
	t.Helper()
	ctx := context.Background()
	seq++
	if h.project == "" {
		h.project = "acme"
	}
	if h.cidr == "" {
		h.cidr = fmt.Sprintf("203.0.113.%d/32", seq)
	}
	if h.family == "" {
		h.family = "IPv4"
	}
	if h.since.IsZero() {
		h.since = windowStart.Add(-24 * time.Hour)
	}
	if h.claimMade.IsZero() {
		h.claimMade = h.since
	}
	if h.purpose == "" {
		h.purpose = "Claim"
	}
	claimKey := fmt.Sprintf("project/%s/ipam.miloapis.com/ipclaims/default/%s", h.project, h.name)
	if !h.retained {
		data := fmt.Sprintf(`{"kind":"IPClaim","metadata":{"name":%q,"namespace":"default","uid":"uid-%s"},"spec":{"ipFamily":%q,"addressScope":%q}}`,
			h.name, h.name, h.family, h.specScope)
		if _, err := db.Exec(ctx,
			`INSERT INTO ipam_objects (key, kind, namespace, name, data, created_at) VALUES ($1, 'IPClaim', 'default', $2, $3, $4)`,
			claimKey, h.name, []byte(data), h.claimMade); err != nil {
			t.Fatalf("seed claim %s: %v", h.name, err)
		}
	}
	var bound *string
	if !h.retained {
		bound = &claimKey
	}
	if _, err := db.Exec(ctx,
		`INSERT INTO ipam_cidr_allocations
		   (pool_key, allocated_cidr, claim_key, allocation_key, ip_family, owner_project, purpose, address_scope, allocated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		poolKey, h.cidr, bound, "alloc-"+h.name, h.family, h.project, h.purpose, h.rowScope, h.since); err != nil {
		t.Fatalf("seed allocation %s: %v", h.name, err)
	}
}

// activate records emission as switched on long ago, with every window before
// the one that has just closed already emitted.
func activate(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	activateAt(t, db, windowStart, windowStart.Add(-365*24*time.Hour))
}

func activateAt(t *testing.T, db *pgxpool.Pool, through, activeFrom time.Time) {
	t.Helper()
	if _, err := db.Exec(context.Background(),
		`INSERT INTO ipam_usage_watermarks (meter, emitted_through, active_from) VALUES ($1, $2, $3)`,
		PublicIPv4AddressSeconds, through, activeFrom); err != nil {
		t.Fatalf("seed watermark: %v", err)
	}
}

func watermark(t *testing.T, db *pgxpool.Pool) time.Time {
	t.Helper()
	var at time.Time
	if err := db.QueryRow(context.Background(),
		`SELECT emitted_through FROM ipam_usage_watermarks WHERE meter = $1`, PublicIPv4AddressSeconds).Scan(&at); err != nil {
		t.Fatalf("read watermark: %v", err)
	}
	return at.UTC()
}

func quantities(events []emission.UsageEvent) map[string]int64 {
	out := map[string]int64{}
	for _, ev := range events {
		out[ev.Resource.Name] += ev.Quantity
	}
	return out
}

func TestPassBillsOnlyPublicIPv4HeldByAClaim(t *testing.T) {
	db := testdb.Pool(t)
	seedPool(t, db)
	activate(t, db)

	seed(t, db, held{name: "whole-window", rowScope: str("Public")})
	seed(t, db, held{name: "part-window", rowScope: str("Public"), since: windowEnd.Add(-100 * time.Second)})
	seed(t, db, held{name: "prefix", rowScope: str("Public"), cidr: "198.51.100.0/30"})
	seed(t, db, held{name: "scope-from-claim", specScope: "Public"})
	seed(t, db, held{name: "reclaimed", rowScope: str("Public"), claimMade: windowEnd.Add(-60 * time.Second)})

	seed(t, db, held{name: "private", rowScope: str("Private"), cidr: "10.0.0.1/32"})
	seed(t, db, held{name: "unknown-scope"})
	seed(t, db, held{name: "ipv6", rowScope: str("Public"), family: "IPv6", cidr: "2001:db8::1/128"})
	seed(t, db, held{name: "retained", rowScope: str("Public"), retained: true})
	seed(t, db, held{name: "after-window", rowScope: str("Public"), since: windowEnd.Add(30 * time.Second)})

	rec := &fakeRecorder{}
	res, err := newTestEmitter(db, rec, clock).Pass(context.Background())
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if !res.Ran || res.Windows != 1 {
		t.Fatalf("want one window emitted, got %+v", res)
	}

	want := map[string]int64{
		"whole-window":     300,
		"part-window":      100,
		"prefix":           300 * 4,
		"scope-from-claim": 300,
		"reclaimed":        60,
	}
	got := quantities(rec.events)
	if len(got) != len(want) {
		t.Errorf("billed %v, want %v", got, want)
	}
	for name, q := range want {
		if got[name] != q {
			t.Errorf("%s: billed %d address-seconds, want %d", name, got[name], q)
		}
	}

	for _, ev := range rec.events {
		if ev.Meter != PublicIPv4AddressSeconds || ev.Project.Name != "acme" || ev.IdempotencyKey == "" {
			t.Errorf("event for %s is malformed: %+v", ev.Resource.Name, ev)
		}
		if ev.Resource.Kind != "IPClaim" || string(ev.Resource.UID) != "uid-"+ev.Resource.Name {
			t.Errorf("event for %s names the wrong resource: %+v", ev.Resource.Name, ev.Resource)
		}
		if ev.OccurredAt.Before(windowStart) || !ev.OccurredAt.Before(windowEnd) {
			t.Errorf("event for %s is stamped %s, outside its window", ev.Resource.Name, ev.OccurredAt)
		}
	}
	if got := watermark(t, db); !got.Equal(windowEnd) {
		t.Errorf("watermark is %s, want %s", got, windowEnd)
	}
}

// Emission switched on 90 seconds into a window must bill nothing from before
// that instant: not the window that had just closed, and not the first 90
// seconds of the one that was open.
func TestFirstPassActivatesAndBillsNothingEarlier(t *testing.T) {
	db := testdb.Pool(t)
	seedPool(t, db)
	seed(t, db, held{name: "long-held", rowScope: str("Public")})

	rec := &fakeRecorder{}
	res, err := newTestEmitter(db, rec, clock).Pass(context.Background())
	if err != nil {
		t.Fatalf("first pass: %v", err)
	}
	if res.Windows != 0 || len(rec.events) != 0 {
		t.Fatalf("the activating pass billed usage from before it: %+v, %d events", res, len(rec.events))
	}
	if got := watermark(t, db); !got.Equal(windowEnd) {
		t.Fatalf("watermark is %s, want %s: the window closed before activation must not be emitted later", got, windowEnd)
	}

	// A pass later in the same window still has nothing to emit.
	if _, err := newTestEmitter(db, rec, clock.Add(time.Minute)).Pass(context.Background()); err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if len(rec.events) != 0 {
		t.Fatalf("billed %d events before the first window after activation closed", len(rec.events))
	}

	// Once the window that was open at activation closes, it is billed from
	// the activation only, and the next window in full.
	if _, err := newTestEmitter(db, rec, clock.Add(2*Window)).Pass(context.Background()); err != nil {
		t.Fatalf("pass after two windows: %v", err)
	}
	if len(rec.events) != 2 {
		t.Fatalf("want two windows billed, got %d events", len(rec.events))
	}
	if want := int64((Window - 90*time.Second) / time.Second); rec.events[0].Quantity != want {
		t.Errorf("the window open at activation billed %d seconds, want %d", rec.events[0].Quantity, want)
	}
	if rec.events[0].OccurredAt.Before(clock) {
		t.Errorf("an event is stamped %s, before activation at %s", rec.events[0].OccurredAt, clock)
	}
	if rec.events[1].Quantity != int64(Window/time.Second) {
		t.Errorf("the next window billed %d seconds, want all of it", rec.events[1].Quantity)
	}
}

// An address released while the emitter was down is not in the catch-up read,
// so none of its unreported windows are billed. This pins the documented
// behaviour (see the package comment); it is a known under-billing.
func TestCatchUpDoesNotBillAddressesReleasedDuringAnOutage(t *testing.T) {
	db := testdb.Pool(t)
	seedPool(t, db)
	activate(t, db)
	seed(t, db, held{name: "kept", rowScope: str("Public")})
	seed(t, db, held{name: "released", rowScope: str("Public")})

	// The emitter is down for an hour, and the address is released in it.
	if _, err := db.Exec(context.Background(),
		`DELETE FROM ipam_cidr_allocations WHERE allocation_key = 'alloc-released'`); err != nil {
		t.Fatalf("release: %v", err)
	}

	rec := &fakeRecorder{}
	res, err := newTestEmitter(db, rec, clock.Add(time.Hour)).Pass(context.Background())
	if err != nil {
		t.Fatalf("catch-up pass: %v", err)
	}
	if res.Windows != 13 {
		t.Fatalf("want 13 windows caught up, got %+v", res)
	}
	got := quantities(rec.events)
	if got["kept"] != 13*300 {
		t.Errorf("kept address billed %d address-seconds, want %d", got["kept"], 13*300)
	}
	if q, ok := got["released"]; ok {
		t.Errorf("released address billed %d address-seconds; catch-up has no record of it", q)
	}
}

func TestPassEmitsEachWindowOnce(t *testing.T) {
	db := testdb.Pool(t)
	seedPool(t, db)
	activate(t, db)
	seed(t, db, held{name: "a", rowScope: str("Public")})

	rec := &fakeRecorder{}
	if _, err := newTestEmitter(db, rec, clock).Pass(context.Background()); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	// Same window still the latest closed: nothing more to emit.
	res, err := newTestEmitter(db, rec, clock.Add(time.Minute)).Pass(context.Background())
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if res.Windows != 0 || len(rec.events) != 1 {
		t.Fatalf("a window was emitted twice: %+v, %d events", res, len(rec.events))
	}

	// Three windows later, the pass catches up on all three.
	res, err = newTestEmitter(db, rec, clock.Add(3*Window)).Pass(context.Background())
	if err != nil {
		t.Fatalf("catch-up pass: %v", err)
	}
	if res.Windows != 3 || len(rec.events) != 4 {
		t.Fatalf("want three more windows, got %+v, %d events", res, len(rec.events))
	}
	keys := map[string]bool{}
	for _, ev := range rec.events {
		if keys[ev.IdempotencyKey] {
			t.Errorf("idempotency key %s used twice", ev.IdempotencyKey)
		}
		keys[ev.IdempotencyKey] = true
	}
}

func TestPassRetriesAWindowTheCollectorRefused(t *testing.T) {
	db := testdb.Pool(t)
	seedPool(t, db)
	activate(t, db)
	seed(t, db, held{name: "a", rowScope: str("Public")})
	seed(t, db, held{name: "b", rowScope: str("Public")})

	failing := &fakeRecorder{failAt: 2}
	if _, err := newTestEmitter(db, failing, clock).Pass(context.Background()); err == nil {
		t.Fatal("want the pass to fail when the collector refuses an event")
	}
	if got := watermark(t, db); !got.Equal(windowStart) {
		t.Fatalf("a failed window moved the watermark to %s", got)
	}

	rec := &fakeRecorder{}
	if _, err := newTestEmitter(db, rec, clock).Pass(context.Background()); err != nil {
		t.Fatalf("retry pass: %v", err)
	}
	if len(rec.events) != 2 {
		t.Fatalf("retry emitted %d events, want both", len(rec.events))
	}
	// The retry repeats the event the first pass got through, under the same
	// id, so billing drops it.
	if failing.events[0].IdempotencyKey != rec.events[0].IdempotencyKey {
		t.Errorf("retry changed the idempotency key: %s then %s",
			failing.events[0].IdempotencyKey, rec.events[0].IdempotencyKey)
	}
}

func TestPassGivesUpOnWindowsTooFarBehind(t *testing.T) {
	db := testdb.Pool(t)
	seedPool(t, db)
	seed(t, db, held{name: "a", rowScope: str("Public"), since: windowEnd.Add(-90 * 24 * time.Hour)})

	behind := windowEnd.Add(-48 * time.Hour)
	activateAt(t, db, behind, behind.Add(-time.Hour))

	rec := &fakeRecorder{}
	res, err := newTestEmitter(db, rec, clock).Pass(context.Background())
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if res.Windows != int(maxCatchUp) || res.Skipped != int(24*time.Hour/Window) {
		t.Fatalf("want %d windows emitted and a day skipped, got %+v", maxCatchUp, res)
	}
	if got := watermark(t, db); !got.Equal(windowEnd) {
		t.Errorf("watermark is %s, want %s", got, windowEnd)
	}
}

func TestPassLeavesTheWindowToTheReplicaHoldingTheLock(t *testing.T) {
	db := testdb.Pool(t)
	seedPool(t, db)
	activate(t, db)
	seed(t, db, held{name: "a", rowScope: str("Public")})

	ctx := context.Background()
	other, err := db.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer other.Release()
	if _, err := other.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockKey); err != nil {
		t.Fatalf("take lock: %v", err)
	}
	defer other.Exec(ctx, `SELECT pg_advisory_unlock($1)`, lockKey) //nolint:errcheck

	rec := &fakeRecorder{}
	res, err := newTestEmitter(db, rec, clock).Pass(ctx)
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if res.Ran || len(rec.events) != 0 {
		t.Fatalf("emitted while another replica held the lock: %+v", res)
	}
}

func TestAddresses(t *testing.T) {
	for prefix, want := range map[int]int64{32: 1, 31: 2, 30: 4, 24: 256} {
		if got := addresses(prefix); got != want {
			t.Errorf("/%d holds %d addresses, want %d", prefix, got, want)
		}
	}
}
