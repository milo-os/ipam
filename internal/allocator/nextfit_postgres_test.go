package allocator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"go.miloapis.com/ipam/internal/scope"
	"go.miloapis.com/ipam/internal/testdb"
	ipamv1alpha1 "go.miloapis.com/ipam/pkg/apis/ipam/v1alpha1"
)

// nextFitPool is a NextFit pool of one block size, as validation requires.
type nextFitPool struct {
	key       string
	prefixLen int
	family    ipamv1alpha1.IPFamily
}

// seedNextFitPool seeds a NextFit pool whose minPrefixLength and
// maxPrefixLength are both prefixLen. reservations may be nil.
func seedNextFitPool(t *testing.T, db *pgxpool.Pool, name, cidr string, prefixLen int, reservations *ipamv1alpha1.ReservationSpec) nextFitPool {
	t.Helper()
	key := seedPool(t, db, name, cidr, func(spec *ipamv1alpha1.IPPoolSpec) {
		spec.Allocation = ipamv1alpha1.AllocationSpec{
			MinPrefixLength: prefixLen, MaxPrefixLength: prefixLen,
			Strategy: ipamv1alpha1.NextFit,
		}
		spec.Reservations = reservations
	})
	return nextFitPool{key: key, prefixLen: prefixLen, family: familyOf(cidr)}
}

// claim allocates one block of the pool's size and commits it. It returns ""
// when the pool is exhausted.
func (p nextFitPool) claim(t *testing.T, db *pgxpool.Pool, claim string) string {
	t.Helper()
	return allocateFamily(t, db, p.family, p.key, claim, p.prefixLen)
}

// The reproduction of milo-os/ipam#241, on a NextFit pool. FirstFit gives the
// fourth claim the freed 192.0.2.1/32.
func TestANextFitPoolGivesTheFreedAddressLast(t *testing.T) {
	db := testdb.Pool(t)
	pool := seedNextFitPool(t, db, "nextfit-repro", "192.0.2.0/29", 32, nil)
	for _, c := range []string{"claim-a", "claim-b", "claim-c"} {
		pool.claim(t, db, c)
	}
	release(t, db, "claim-b")

	if got := pool.claim(t, db, "claim-d"); got != "192.0.2.3/32" {
		t.Errorf("claim-d got %s, want 192.0.2.3/32, the address after the last one given", got)
	}
}

// The same reproduction on a pool that reserves its first address. FirstFit
// gives the fourth claim the freed 192.0.2.2/32.
func TestANextFitPoolGivesTheFreedAddressLastPastAReservation(t *testing.T) {
	db := testdb.Pool(t)
	pool := seedNextFitPool(t, db, "nextfit-repro-reserved", "192.0.2.0/29", 32,
		&ipamv1alpha1.ReservationSpec{Leading: 1, UnitPrefixLength: 32})
	for _, c := range []string{"claim-a", "claim-b", "claim-c"} {
		pool.claim(t, db, c)
	}
	release(t, db, "claim-b")

	if got := pool.claim(t, db, "claim-d"); got != "192.0.2.4/32" {
		t.Errorf("claim-d got %s, want 192.0.2.4/32, the address after the last one given", got)
	}
}

// At the end of the range the order wraps to the start and skips the held
// blocks, so the freed address comes back only after every other free one.
// FirstFit gives F the freed 192.0.2.2/32.
func TestTheNextFitOrderWrapsAndSkipsTheHeldBlocks(t *testing.T) {
	db := testdb.Pool(t)
	pool := seedNextFitPool(t, db, "nextfit-wrap", "192.0.2.0/29", 32, nil)
	for _, c := range []string{"claim-a", "claim-b", "claim-c", "claim-d", "claim-e"} {
		pool.claim(t, db, c)
	}
	release(t, db, "claim-c")

	for _, step := range []struct{ claim, want string }{
		{"claim-f", "192.0.2.5/32"},
		{"claim-g", "192.0.2.6/32"},
		{"claim-h", "192.0.2.7/32"},
		{"claim-i", "192.0.2.2/32"},
	} {
		if got := pool.claim(t, db, step.claim); got != step.want {
			t.Fatalf("%s got %s, want %s", step.claim, got, step.want)
		}
	}
	if got := pool.claim(t, db, "claim-j"); got != "" {
		t.Errorf("claim-j got %s from a full pool, want exhaustion", got)
	}
}

// Claims through many connections run one at a time under the pool's lock, so
// each reads the position the one before it wrote. The herd gets distinct
// blocks, each after the one before, and none gets the freed 192.0.2.1/32,
// which FirstFit gives to the first of them.
func TestAHerdOfNextFitClaimsGetsDistinctBlocksInOrder(t *testing.T) {
	const herd = 16
	db := testdb.Pool(t, testdb.MaxConns(herd+4))
	pool := seedNextFitPool(t, db, "nextfit-herd", "192.0.2.0/24", 32, nil)
	for _, c := range []string{"claim-a", "claim-b", "claim-c"} {
		pool.claim(t, db, c)
	}
	release(t, db, "claim-b")

	var (
		wg    sync.WaitGroup
		start = make(chan struct{})
		errs  = make([]error, herd)
		cidrs = make([]string, herd)
	)
	for i := range herd {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ctx := context.Background()
			claim := "herd-" + itoa(i)
			tx, err := db.Begin(ctx)
			if err != nil {
				errs[i] = err
				return
			}
			cidr, err := NewPostgresPrefixAllocator().AllocatePrefix(ctx, tx, PrefixRequest{
				PoolKey: pool.key, PrefixLen: 32, IPFamily: "IPv4",
				ClaimKey: claim, AllocationKey: claim, OwnerProject: testProject,
			})
			if err != nil {
				_ = tx.Rollback(ctx)
				errs[i] = err
				return
			}
			errs[i] = tx.Commit(ctx)
			cidrs[i] = cidr
		}(i)
	}
	close(start)
	wg.Wait()

	got := map[string]bool{}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("herd claim %d: %v", i, err)
		}
		got[cidrs[i]] = true
	}
	// The herd ran one claim at a time, so "each after the one before" is the
	// run of addresses after the last one given before it, with no gap.
	for i := range herd {
		want := "192.0.2." + itoa(3+i) + "/32"
		if !got[want] {
			t.Errorf("no herd claim got %s; the herd got %v", want, cidrs)
		}
	}
	if next := pool.claim(t, db, "claim-after"); next != "192.0.2."+itoa(3+herd)+"/32" {
		t.Errorf("the claim after the herd got %s, want 192.0.2.%d/32", next, 3+herd)
	}
}

// The floor is a cache that every delete lowers. The position is state that a
// delete must not move. One delete on a NextFit pool shows both rows following
// their opposite rules.
//
// The pool gave its first three addresses under FirstFit, which left a floor
// row, and then switched to NextFit.
func TestADeleteLowersTheFloorAndLeavesThePosition(t *testing.T) {
	db := testdb.Pool(t)
	ctx := context.Background()
	poolKey := seedPool(t, db, "nextfit-delete", "192.0.2.0/29")
	for _, c := range []string{"claim-a", "claim-b", "claim-c"} {
		allocate(t, db, poolKey, c, 32)
	}
	pool := switchToNextFit(t, db, poolKey, 32)
	pool.claim(t, db, "claim-d")
	pool.claim(t, db, "claim-e")
	digest := scope.EmptyAddressSpaceDigest()
	if got := readPosition(t, db, poolKey); got != "192.0.2.5" {
		t.Fatalf("position before the delete = %s, want 192.0.2.5", got)
	}

	release(t, db, "claim-b")

	if got := readPosition(t, db, poolKey); got != "192.0.2.5" {
		t.Errorf("position after the delete = %s, want 192.0.2.5: a delete moved it", got)
	}
	floor, err := readSearchFloor(ctx, db, poolKey, digest)
	if err != nil {
		t.Fatalf("read floor: %v", err)
	}
	if floor.String() != "192.0.2.1" {
		t.Errorf("floor after the delete = %v, want 192.0.2.1, the freed address", floor)
	}
}

// The position is written in the claim's transaction, so a claim that rolls
// back skips no block. FirstFit gives claim-d the freed 192.0.2.1/32.
func TestARolledBackNextFitClaimLeavesThePosition(t *testing.T) {
	db := testdb.Pool(t)
	ctx := context.Background()
	pool := seedNextFitPool(t, db, "nextfit-rollback", "192.0.2.0/29", 32, nil)
	for _, c := range []string{"claim-a", "claim-b", "claim-c"} {
		pool.claim(t, db, c)
	}
	release(t, db, "claim-b")

	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := NewPostgresPrefixAllocator().AllocatePrefix(ctx, tx, PrefixRequest{
		PoolKey: pool.key, PrefixLen: 32, IPFamily: "IPv4",
		ClaimKey: "claim-x", AllocationKey: "claim-x", OwnerProject: testProject,
	}); err != nil {
		t.Fatalf("allocate claim-x: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}

	if got := pool.claim(t, db, "claim-d"); got != "192.0.2.3/32" {
		t.Errorf("claim-d got %s, want 192.0.2.3/32, the block the rolled-back claim had", got)
	}
}

// A claim that names its address searches nothing, so it leaves the position.
// FirstFit gives claim-d the freed 192.0.2.1/32.
func TestANamedAddressLeavesTheNextFitPosition(t *testing.T) {
	db := testdb.Pool(t)
	pool := seedNextFitPool(t, db, "nextfit-named", "192.0.2.0/29", 32, nil)
	for _, c := range []string{"claim-a", "claim-b", "claim-c"} {
		pool.claim(t, db, c)
	}
	release(t, db, "claim-b")

	if got, err := claimAddress(t, db, PrefixRequest{
		PoolKey: pool.key, PrefixLen: 32, ClaimKey: "claim-named", Address: "192.0.2.5",
	}); err != nil || got != "192.0.2.5/32" {
		t.Fatalf("named claim = %s, %v; want 192.0.2.5/32", got, err)
	}

	if got := pool.claim(t, db, "claim-d"); got != "192.0.2.3/32" {
		t.Errorf("claim-d got %s, want 192.0.2.3/32: the named claim moved the position", got)
	}
}

// switchToNextFit sets an existing pool's strategy to NextFit and both of its
// limits to prefixLen, as an operator's update would.
func switchToNextFit(t *testing.T, db *pgxpool.Pool, poolKey string, prefixLen int) nextFitPool {
	t.Helper()
	if _, err := db.Exec(context.Background(),
		`UPDATE ipam_objects
		    SET data = convert_to(
		            jsonb_set(ipam_data_to_jsonb(data), '{spec,allocation}',
		                      jsonb_build_object('strategy', 'NextFit',
		                                         'minPrefixLength', $2::int,
		                                         'maxPrefixLength', $2::int))::text,
		            'UTF8')
		  WHERE key = $1`, poolKey, prefixLen); err != nil {
		t.Fatalf("switch pool %q to NextFit: %v", poolKey, err)
	}
	return nextFitPool{key: poolKey, prefixLen: prefixLen, family: ipamv1alpha1.IPv4}
}

// readPosition returns the NextFit position of the pool's default address
// space, or "<none>". It reads the row as a claim's search does.
func readPosition(t *testing.T, db *pgxpool.Pool, poolKey string) string {
	t.Helper()
	read, err := scanPosition(db.QueryRow(context.Background(), readPositionSQL,
		poolKey, scope.EmptyAddressSpaceDigest()), poolKey)
	if err != nil {
		t.Fatalf("read position: %v", err)
	}
	if !read.found {
		return "<none>"
	}
	return read.next.String()
}

// With no position row, as in a pool switched from FirstFit, the first search
// starts just after the highest claim. A reservation and a carve above that
// claim do not count: the order does not give them. FirstFit gives claim-d the
// freed 192.0.2.1/32; a start after the carve at the end of the range would
// wrap and give it too.
func TestWithNoPositionTheSearchStartsAfterTheHighestClaim(t *testing.T) {
	db := testdb.Pool(t)
	poolKey := seedPool(t, db, "nextfit-no-row", "192.0.2.0/29")
	for _, c := range []string{"claim-a", "claim-b", "claim-c"} {
		allocate(t, db, poolKey, c, 32)
	}
	release(t, db, "claim-b")
	withhold(t, db, poolKey, "reserved-6", "192.0.2.6/32", "Reservation")
	withhold(t, db, poolKey, "carved-7", "192.0.2.7/32", "PoolCarve")
	pool := switchToNextFit(t, db, poolKey, 32)

	if got := pool.claim(t, db, "claim-d"); got != "192.0.2.3/32" {
		t.Errorf("claim-d got %s, want 192.0.2.3/32, the address after the highest claim", got)
	}
}

// Any position is safe. One outside the range, below or above it, gives the
// lowest free block, and the position after it lies inside the range: the
// next claim gets the block after it, not the address freed meanwhile, which
// FirstFit gives.
func TestAPositionOutsideTheRangeRecovers(t *testing.T) {
	for _, tc := range []struct{ name, position string }{
		{"below the range", "192.0.1.200"},
		{"above the range", "192.0.2.200"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testdb.Pool(t)
			pool := seedNextFitPool(t, db, "nextfit-outside", "192.0.2.0/29", 32, nil)
			for _, c := range []string{"claim-a", "claim-b", "claim-c"} {
				pool.claim(t, db, c)
			}
			release(t, db, "claim-b")
			setPosition(t, db, pool.key, tc.position)

			if got := pool.claim(t, db, "claim-d"); got != "192.0.2.1/32" {
				t.Fatalf("claim-d got %s, want 192.0.2.1/32, the lowest free block", got)
			}
			release(t, db, "claim-a")
			if got := pool.claim(t, db, "claim-e"); got != "192.0.2.3/32" {
				t.Errorf("claim-e got %s, want 192.0.2.3/32, after the block claim-d got", got)
			}
		})
	}
}

// A carve takes a block for a child pool out of every address space at once,
// so it has no position: it takes the lowest block free in every space, as
// FirstFit does, and moves no position. A NextFit search would carve
// 192.0.2.5/32.
func TestACarveFromANextFitPoolTakesTheLowestFreeBlock(t *testing.T) {
	db := testdb.Pool(t)
	ctx := context.Background()
	pool := seedNextFitPool(t, db, "nextfit-carve", "192.0.2.0/29", 32, nil)
	for _, c := range []string{"claim-a", "claim-b", "claim-c", "claim-d", "claim-e"} {
		pool.claim(t, db, c)
	}
	for _, c := range []string{"claim-b", "claim-c", "claim-d"} {
		release(t, db, c)
	}
	// Another space holds 192.0.2.0/32 and 192.0.2.1/32.
	other := spaceOf("net-b")
	allocateInSpace(t, db, pool.key, "other-a", other, 32)
	allocateInSpace(t, db, pool.key, "other-b", other, 32)

	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	block, err := carveFromPool(ctx, tx, pool.key, 32, poolCarve{
		AllocationKey: "child-pool", ClassName: "child",
		ScopeDigest: scope.PoolDigest(scope.PoolTenancy{Owner: testProject}, nil),
		IPFamily:    "IPv4", OwnerProject: testProject,
	})
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("carve: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if block.String() != "192.0.2.2/32" {
		t.Fatalf("carve took %s, want 192.0.2.2/32, the lowest block free in every space", block)
	}

	// Had the carve moved the position to 192.0.2.3, the claim would get it.
	if got := pool.claim(t, db, "claim-f"); got != "192.0.2.5/32" {
		t.Errorf("claim-f got %s, want 192.0.2.5/32: the carve moved the position", got)
	}
}

// A child pool made with spec.parentPoolRef carves through AllocatePrefix. Its
// search treats NextFit as FirstFit, so it reads and writes no position: no
// statement it sends names the position's table.
func TestAChildPoolCarveReadsAndWritesNoNextFitPosition(t *testing.T) {
	rec := &statementRecorder{}
	db := testdb.Pool(t, func(c *pgxpool.Config) { c.ConnConfig.Tracer = rec })
	pool := seedNextFitPool(t, db, "nextfit-child-carve", "192.0.2.0/29", 32, nil)
	pool.claim(t, db, "claim-a")

	rec.start()
	_, err := claimAddress(t, db, PrefixRequest{
		PoolKey: pool.key, PrefixLen: 32, ClaimKey: "child-pool", Carve: true,
	})
	sent := rec.stop()
	if err != nil {
		t.Fatalf("carve: %v", err)
	}
	for _, sql := range sent {
		if strings.Contains(sql, "ipam_pool_next_address") {
			t.Errorf("the carve sent %q", sql)
		}
	}
}

// statementRecorder is a pgx tracer that records the text of every statement
// sent while it is on, alone or in a batch.
type statementRecorder struct {
	mu   sync.Mutex
	on   bool
	sent []string
}

func (r *statementRecorder) start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.on, r.sent = true, nil
}

func (r *statementRecorder) stop() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.on = false
	return r.sent
}

func (r *statementRecorder) record(sql string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.on {
		r.sent = append(r.sent, sql)
	}
}

func (r *statementRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	r.record(d.SQL)
	return ctx
}

func (r *statementRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TraceBatchStart records every queued statement, read or not: pgx reports a
// batched statement only here, never through TraceQueryStart.
func (r *statementRecorder) TraceBatchStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceBatchStartData) context.Context {
	for _, q := range d.Batch.QueuedQueries {
		r.record(q.SQL)
	}
	return ctx
}

func (r *statementRecorder) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *statementRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A /64 holds 2^64 addresses, so the order does not come back to the start in
// practice, and a freed IPv6 address does not come back at all. FirstFit gives
// each short-lived claim 2001:db8:0:1000::3.
func TestEachShortLivedIPv6ClaimGetsANewAddress(t *testing.T) {
	db := testdb.Pool(t)
	pool := seedNextFitPool(t, db, "nextfit-ipv6", "2001:db8:0:1000::/64", 128, nil)
	for _, c := range []string{"claim-a", "claim-b", "claim-c"} {
		pool.claim(t, db, c)
	}

	for i, want := range []string{"::3", "::4", "::5", "::6", "::7"} {
		claim := "short-" + itoa(i)
		if got := pool.claim(t, db, claim); got != "2001:db8:0:1000"+want+"/128" {
			t.Fatalf("%s got %s, want 2001:db8:0:1000%s/128", claim, got, want)
		}
		release(t, db, claim)
	}
	if got := pool.claim(t, db, "claim-d"); got != "2001:db8:0:1000::8/128" {
		t.Errorf("claim-d got %s, want 2001:db8:0:1000::8/128", got)
	}
}

// Each address space has its own position, so spaces that fill independently
// keep independent orders. With one position for the pool, b-1 would start
// after a-3 and get 192.0.2.3/32. FirstFit gives a-4 the freed 192.0.2.1/32.
func TestEachAddressSpaceHasItsOwnNextFitPosition(t *testing.T) {
	db := testdb.Pool(t)
	pool := seedNextFitPool(t, db, "nextfit-spaces", "192.0.2.0/29", 32, nil)
	netA, netB := spaceOf("net-a"), spaceOf("net-b")
	for _, c := range []string{"a-1", "a-2", "a-3"} {
		allocateInSpace(t, db, pool.key, c, netA, 32)
	}
	release(t, db, "a-2")

	for _, step := range []struct{ claim, space, want string }{
		{"b-1", netB, "192.0.2.0/32"},
		{"a-4", netA, "192.0.2.3/32"},
		{"b-2", netB, "192.0.2.1/32"},
	} {
		if got := allocateInSpace(t, db, pool.key, step.claim, step.space, 32); got != step.want {
			t.Fatalf("%s got %s, want %s", step.claim, got, step.want)
		}
	}
}

// A retained allocation stays held (milo-os/ipam#107), and the order skips it
// as it skips any held block. When claim-f searches, the position is on the
// retained 10.80.1.0/24, so claim-f gets the next free block. FirstFit gives
// claim-f the freed 10.80.0.0/24.
func TestTheNextFitOrderSkipsARetainedBlock(t *testing.T) {
	db := testdb.Pool(t)
	pool := seedNextFitPool(t, db, "nextfit-retained", "10.80.0.0/22", 24, nil)
	pool.claim(t, db, "claim-a")
	allocateWithPolicy(t, db, pool.key, "claim-b", "alloc-b", ipamv1alpha1.ReclaimRetain)
	pool.claim(t, db, "claim-c")
	pool.claim(t, db, "claim-d")
	// The order wraps: claim-e gets the freed first block, and the position
	// moves to claim-b's block.
	release(t, db, "claim-a")
	pool.claim(t, db, "claim-e")
	releaseRetained(t, db, "claim-b")
	release(t, db, "claim-c")
	release(t, db, "claim-e")

	for _, step := range []struct{ claim, want string }{
		{"claim-f", "10.80.2.0/24"},
		{"claim-g", "10.80.0.0/24"},
		{"claim-h", ""},
	} {
		if got := pool.claim(t, db, step.claim); got != step.want {
			t.Fatalf("%s got %q, want %q: the retained 10.80.1.0/24 must stay held", step.claim, got, step.want)
		}
	}
}

// A retained block whose lease ends goes back into use when the position
// reaches it, as any freed block does. FirstFit gives claim-d the released
// 10.80.0.0/24 (TestEnforceReleasesADueAllocationAndReissuesItsAddress).
func TestABlockWhoseLeaseEndsWaitsForTheNextFitPosition(t *testing.T) {
	db := testdb.Pool(t)
	pool := seedNextFitPool(t, db, "nextfit-lease", "10.80.0.0/22", 24, nil)
	retain(t, db, pool.key, "claim-a", "alloc-a")
	pool.claim(t, db, "claim-b")
	pool.claim(t, db, "claim-c")
	makeDue(t, db, "alloc-a")
	if res := sweep(t, db, SweepEnforce); res.Released != 1 {
		t.Fatalf("sweep = %+v, want alloc-a released", res)
	}

	for _, step := range []struct{ claim, want string }{
		{"claim-d", "10.80.3.0/24"},
		{"claim-e", "10.80.0.0/24"},
	} {
		if got := pool.claim(t, db, step.claim); got != step.want {
			t.Fatalf("%s got %s, want %s", step.claim, got, step.want)
		}
	}
}

// setPosition writes the NextFit position of the pool's default address
// space, as a claim does.
func setPosition(t *testing.T, db *pgxpool.Pool, poolKey, next string) {
	t.Helper()
	if _, err := db.Exec(context.Background(), writePositionSQL,
		poolKey, scope.EmptyAddressSpaceDigest(), next); err != nil {
		t.Fatalf("set position: %v", err)
	}
}

// expectOutsideLimits fails t unless err is the refusal of checkPoolLimits
// that names the pool and the limit. The registry answers it with the 400
// PrefixLengthRejected.
func expectOutsideLimits(t *testing.T, err error, pool, limit string) {
	t.Helper()
	if !errors.Is(err, ErrPrefixLengthOutsideLimits) {
		t.Fatalf("returned %v, want %v", err, ErrPrefixLengthOutsideLimits)
	}
	for _, want := range []string{`"` + pool + `"`, limit} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q does not name %s", err.Error(), want)
		}
	}
}

// A NextFit pool gives out one block size, and its limits refuse a claim of
// another size before any search. The refused claim leaves the position:
// claim-d gets the block after the last one given, not the freed
// 192.0.2.4/30 that FirstFit gives.
func TestAClaimOfAnotherSizeOnANextFitPoolIsRefusedAndLeavesThePosition(t *testing.T) {
	db := testdb.Pool(t)
	pool := seedNextFitPool(t, db, "nextfit-size", "192.0.2.0/28", 30, nil)
	for _, c := range []string{"claim-a", "claim-b", "claim-c"} {
		pool.claim(t, db, c)
	}
	release(t, db, "claim-b")

	for _, tc := range []struct {
		prefixLen int
		limit     string
	}{
		{29, "/29 is less than minPrefixLength 30"},
		{31, "/31 is greater than maxPrefixLength 30"},
	} {
		_, err := claimAddress(t, db, PrefixRequest{
			PoolKey: pool.key, PrefixLen: tc.prefixLen, ClaimKey: "claim-other-size",
		})
		expectOutsideLimits(t, err, "nextfit-size", tc.limit)
	}

	if got := pool.claim(t, db, "claim-d"); got != "192.0.2.12/30" {
		t.Errorf("claim-d got %s, want 192.0.2.12/30: a refused claim moved the position", got)
	}
}

// A carve takes its block through the same limits as a claim, so a carve of
// another size from a NextFit pool gets the same refusal and carves nothing.
func TestACarveOfAnotherSizeFromANextFitPoolIsRefused(t *testing.T) {
	db := testdb.Pool(t)
	ctx := context.Background()
	pool := seedNextFitPool(t, db, "nextfit-carve-size", "192.0.2.0/28", 30, nil)

	for _, tc := range []struct {
		prefixLen int
		limit     string
	}{
		{29, "/29 is less than minPrefixLength 30"},
		{31, "/31 is greater than maxPrefixLength 30"},
	} {
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		_, err = carveFromPool(ctx, tx, pool.key, tc.prefixLen, poolCarve{
			AllocationKey: "child-pool", ClassName: "child",
			ScopeDigest: scope.PoolDigest(scope.PoolTenancy{Owner: testProject}, nil),
			IPFamily:    "IPv4", OwnerProject: testProject,
		})
		_ = tx.Rollback(ctx)
		expectOutsideLimits(t, err, "nextfit-carve-size", tc.limit)
	}
	if n := countAllocations(t, db, pool.key); n != 0 {
		t.Errorf("the refused carves left %d allocations, want 0", n)
	}
}
