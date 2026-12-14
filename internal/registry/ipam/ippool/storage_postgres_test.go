package ippool

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	"go.miloapis.com/ipam/internal/allocator"
	"go.miloapis.com/ipam/internal/registry/ipam/ipclass"
	pgstore "go.miloapis.com/ipam/internal/storage/postgres"
	"go.miloapis.com/ipam/internal/tenant"
	"go.miloapis.com/ipam/internal/testdb"
	"go.miloapis.com/ipam/pkg/apis/ipam"
	ipaminstall "go.miloapis.com/ipam/pkg/apis/ipam/install"
	ipamv1alpha1 "go.miloapis.com/ipam/pkg/apis/ipam/v1alpha1"
)

// poolCtx is the context a project-scoped caller arrives with. IPPool is
// cluster-scoped, but the generic store still reads the namespace the endpoint
// handler would have set.
func poolCtx(project string) context.Context {
	ctx := genericapirequest.WithUser(context.Background(), &user.DefaultInfo{
		Name: "someone",
		Extra: map[string][]string{
			tenant.ExtraParentAPIGroup: {tenant.ParentAPIGroupProject},
			tenant.ExtraParentType:     {tenant.ParentTypeProject},
			tenant.ExtraParentName:     {project},
		},
	})
	return genericapirequest.WithNamespace(ctx, metav1.NamespaceNone)
}

func newTestScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	ipaminstall.Install(scheme)
	return scheme
}

func newRESTOptionsGetter(t *testing.T, scheme *runtime.Scheme, db *pgxpool.Pool) *pgstore.RESTOptionsGetter {
	t.Helper()
	getter, err := pgstore.NewRESTOptionsGetter(db.Config().ConnString())
	if err != nil {
		t.Fatalf("rest options getter: %v", err)
	}
	getter.SetCodec(serializer.NewCodecFactory(scheme).LegacyCodec(ipamv1alpha1.SchemeGroupVersion))
	return getter
}

func newPostgresPoolStorage(t *testing.T, db *pgxpool.Pool) *AllocatingIPPoolREST {
	t.Helper()
	scheme := newTestScheme()
	getter := newRESTOptionsGetter(t, scheme, db)
	codec := serializer.NewCodecFactory(scheme).LegacyCodec(ipamv1alpha1.SchemeGroupVersion)

	store, _, err := NewIPPoolStorage(scheme, getter, allocator.NewPostgresPrefixAllocator(), db, codec)
	if err != nil {
		t.Fatalf("pool storage: %v", err)
	}
	t.Cleanup(store.Destroy)
	return store
}

func rootPoolObj(name, cidr string, family ipam.IPFamily) *ipam.IPPool {
	return &ipam.IPPool{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       ipam.IPPoolSpec{CIDR: cidr, IPFamily: family},
	}
}

func childOf(parent, name string, prefixLength int) *ipam.IPPool {
	return &ipam.IPPool{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: ipam.IPPoolSpec{
			ParentPoolRef: &ipam.LocalRef{Name: parent},
			PrefixLength:  prefixLength,
		},
	}
}

func createPool(t *testing.T, s *AllocatingIPPoolREST, ctx context.Context, p *ipam.IPPool) error {
	t.Helper()
	_, err := s.Create(ctx, p, nil, &metav1.CreateOptions{})
	return err
}

// Carving a child pool under a name already taken is a name collision, not a
// service fault: the second create is refused with a 409 that names the pool
// and carries no schema detail.
func TestCreatingTheSameChildPoolNameTwiceConflicts(t *testing.T) {
	s := newPostgresPoolStorage(t, testdb.Pool(t))
	ctx := poolCtx("tenant-a")

	if err := createPool(t, s, ctx, rootPoolObj("parent", "10.171.0.0/16", ipam.IPv4)); err != nil {
		t.Fatalf("create root pool: %v", err)
	}
	if err := createPool(t, s, ctx, childOf("parent", "child", 24)); err != nil {
		t.Fatalf("create child pool: %v", err)
	}

	err := createPool(t, s, ctx, childOf("parent", "child", 24))
	if err == nil {
		t.Fatal("second Create succeeded; a duplicate child pool name must be refused")
	}
	t.Logf("second create: %v", err)
	if !apierrors.IsConflict(err) {
		t.Errorf("Create returned %v (%T), want a 409 Conflict", err, err)
	}
	for _, leak := range []string{"ipam_cidr_allocations", "ipam_objects", "constraint", "SQLSTATE", "23505"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("conflict message leaks schema detail %q: %v", leak, err)
		}
	}
	if !strings.Contains(err.Error(), "child") {
		t.Errorf("conflict message does not name the pool: %v", err)
	}
}

// A second root pool over space the first already holds would hand the same
// address to unrelated claims, because IPAM enforces uniqueness within a pool.
func TestOverlappingRootPoolsAreRefusedWithinAProject(t *testing.T) {
	s := newPostgresPoolStorage(t, testdb.Pool(t))
	ctx := poolCtx("tenant-a")

	if err := createPool(t, s, ctx, rootPoolObj("wide", "10.171.0.0/16", ipam.IPv4)); err != nil {
		t.Fatalf("create first root pool: %v", err)
	}

	err := createPool(t, s, ctx, rootPoolObj("narrow", "10.171.0.0/24", ipam.IPv4))
	if !apierrors.IsConflict(err) {
		t.Fatalf("Create returned %v, want Conflict", err)
	}
	if !strings.Contains(err.Error(), "wide") {
		t.Errorf("error %q does not name the pool that was collided with", err)
	}

	if _, err := s.Get(ctx, "narrow", &metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("refused pool was persisted anyway: %v", err)
	}
}

// Containment is symmetric: the wider range is refused against the narrower one
// already held, not only the other way round.
func TestARootPoolContainingAnExistingOneIsRefused(t *testing.T) {
	s := newPostgresPoolStorage(t, testdb.Pool(t))
	ctx := poolCtx("tenant-a")

	if err := createPool(t, s, ctx, rootPoolObj("narrow", "10.171.0.0/24", ipam.IPv4)); err != nil {
		t.Fatalf("create first root pool: %v", err)
	}
	if err := createPool(t, s, ctx, rootPoolObj("wide", "10.171.0.0/16", ipam.IPv4)); !apierrors.IsConflict(err) {
		t.Fatalf("Create returned %v, want Conflict", err)
	}
}

// Adjacent ranges share no address, and a project carving its space into
// several root pools is the ordinary case.
func TestNonOverlappingRootPoolsAreAccepted(t *testing.T) {
	s := newPostgresPoolStorage(t, testdb.Pool(t))
	ctx := poolCtx("tenant-a")

	if err := createPool(t, s, ctx, rootPoolObj("first", "10.171.0.0/24", ipam.IPv4)); err != nil {
		t.Fatalf("create first root pool: %v", err)
	}
	if err := createPool(t, s, ctx, rootPoolObj("second", "10.171.1.0/24", ipam.IPv4)); err != nil {
		t.Fatalf("create adjacent root pool: %v", err)
	}
	if err := createPool(t, s, ctx, rootPoolObj("v6", "2001:db8::/40", ipam.IPv6)); err != nil {
		t.Fatalf("create IPv6 root pool: %v", err)
	}
}

// Private space is tenant-scoped: two projects both holding 10.0.0.0/8 are
// separate address spaces, and refusing the second would be wrong.
func TestTwoProjectsMayHoldOverlappingRootPools(t *testing.T) {
	s := newPostgresPoolStorage(t, testdb.Pool(t))

	if err := createPool(t, s, poolCtx("tenant-a"), rootPoolObj("private", "10.0.0.0/8", ipam.IPv4)); err != nil {
		t.Fatalf("create in tenant-a: %v", err)
	}
	if err := createPool(t, s, poolCtx("tenant-b"), rootPoolObj("private", "10.0.0.0/8", ipam.IPv4)); err != nil {
		t.Fatalf("create in tenant-b: %v", err)
	}
}

// Re-creating a pool is the far more common mistake, and reporting an overlap
// with itself would send the operator looking for a second pool.
func TestRecreatingARootPoolReportsAlreadyExists(t *testing.T) {
	s := newPostgresPoolStorage(t, testdb.Pool(t))
	ctx := poolCtx("tenant-a")

	if err := createPool(t, s, ctx, rootPoolObj("only", "10.171.0.0/16", ipam.IPv4)); err != nil {
		t.Fatalf("create root pool: %v", err)
	}
	if err := createPool(t, s, ctx, rootPoolObj("only", "10.171.0.0/16", ipam.IPv4)); !apierrors.IsAlreadyExists(err) {
		t.Fatalf("Create returned %v, want AlreadyExists", err)
	}
}

// A pool and the class that provisions pools must refuse the same reservations.
// A rule enforced on one alone lets a class hold a reservation that its own
// pools reject.
func TestTheSameBadReservationIsRefusedOnAPoolAndOnAClass(t *testing.T) {
	db := testdb.Pool(t)
	scheme := newTestScheme()
	getter := newRESTOptionsGetter(t, scheme, db)

	poolStore := newPostgresPoolStorage(t, db)
	classStore, _, err := ipclass.NewClassStorage(scheme, getter, nil, db)
	if err != nil {
		t.Fatalf("class storage: %v", err)
	}
	t.Cleanup(classStore.Destroy)

	ctx := poolCtx("tenant-a")

	for _, tc := range []struct {
		name string
		res  ipam.ReservationSpec
		want string
	}{
		{
			name: "positions reserved without a unit size",
			res:  ipam.ReservationSpec{Leading: 1},
			want: "unitPrefixLength",
		},
		{
			name: "more positions than one transaction should materialise",
			res:  ipam.ReservationSpec{Leading: 2000, UnitPrefixLength: 24},
			want: "leading + trailing",
		},
		{
			name: "unit size outside the family",
			res:  ipam.ReservationSpec{Leading: 1, UnitPrefixLength: 96},
			want: "must be in [1, 32]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tc.res

			pool := rootPoolObj("reserving-pool", "10.0.0.0/16", ipam.IPv4)
			pool.Spec.Reservations = &res
			poolErr := createPool(t, poolStore, ctx, pool)

			class := &ipam.IPClass{
				ObjectMeta: metav1.ObjectMeta{Name: "reserving-class"},
				Spec: ipam.IPClassSpec{
					IPFamily:     ipam.IPv4,
					PoolPer:      []string{"project"},
					Reservations: &res,
				},
			}
			_, classErr := classStore.Create(ctx, class, nil, &metav1.CreateOptions{})

			if !apierrors.IsInvalid(poolErr) {
				t.Fatalf("pool create returned %v, want Invalid", poolErr)
			}
			if !apierrors.IsInvalid(classErr) {
				t.Fatalf("class create returned %v, want Invalid", classErr)
			}
			for _, err := range []error{poolErr, classErr} {
				if !strings.Contains(err.Error(), "spec.reservations") {
					t.Errorf("error %q does not point at spec.reservations", err)
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Errorf("error %q does not explain %q", err, tc.want)
				}
			}
		})
	}
}

// A pool's own withheld positions are held by the pool, not allocated from it.
// Counting them as allocations makes every pool that withholds anything
// permanently undeletable, with an error naming claims that do not exist.
func TestAPoolThatWithholdsSpaceIsStillDeletable(t *testing.T) {
	db := testdb.Pool(t)
	s := newPostgresPoolStorage(t, db)
	ctx := poolCtx("tenant-a")

	pool := rootPoolObj("reserving", "10.180.0.0/16", ipam.IPv4)
	pool.Spec.Reservations = &ipam.ReservationSpec{Leading: 1, UnitPrefixLength: 24}
	if err := createPool(t, s, ctx, pool); err != nil {
		t.Fatalf("create pool: %v", err)
	}

	poolKey := poolStorageKey("tenant-a", "reserving")
	alloc := allocator.NewPostgresPrefixAllocator()
	claimKey := "tenant-a/ipclaims/c1"

	// The positions are written the first time the pool is asked for space.
	tx, err := db.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	cidr, err := alloc.AllocatePrefix(context.Background(), tx, allocator.PrefixRequest{
		PoolKey: poolKey, PrefixLen: 24, IPFamily: "IPv4",
		ClaimKey: claimKey, OwnerProject: "tenant-a",
	})
	if err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatalf("AllocatePrefix: %v", err)
	}
	if _, err := alloc.Release(context.Background(), tx, claimKey); err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatalf("Release: %v", err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if cidr == "10.180.0.0/24" {
		t.Fatalf("claim received %s, the withheld block", cidr)
	}

	var reserved int
	if err := db.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM ipam_cidr_allocations
		  WHERE pool_key = $1 AND purpose = 'Reservation'`, poolKey).Scan(&reserved); err != nil {
		t.Fatalf("count reservations: %v", err)
	}
	if reserved != 1 {
		t.Fatalf("pool holds %d withheld positions, want 1", reserved)
	}

	if _, _, err := s.Delete(ctx, "reserving", nil, &metav1.DeleteOptions{}); err != nil {
		t.Fatalf("Delete returned %v; a pool holding only its own withheld space must be deletable", err)
	}

	var left int
	if err := db.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM ipam_cidr_allocations WHERE pool_key = $1`, poolKey).Scan(&left); err != nil {
		t.Fatalf("count remaining allocations: %v", err)
	}
	if left != 0 {
		t.Errorf("%d allocation row(s) outlived the pool", left)
	}
}

// claimAddress gives claimKey one /32 of the pool, as a claim's create does,
// and returns it.
func claimAddress(t *testing.T, db *pgxpool.Pool, poolKey, claimKey string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cidr, err := allocator.NewPostgresPrefixAllocator().AllocatePrefix(ctx, tx, allocator.PrefixRequest{
		PoolKey: poolKey, PrefixLen: 32, IPFamily: "IPv4", ClaimKey: claimKey,
	})
	if err != nil {
		t.Fatalf("claim %s: %v", claimKey, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit claim %s: %v", claimKey, err)
	}
	return cidr
}

// releaseAddress frees the block of claimKey, as a claim's delete does.
func releaseAddress(t *testing.T, db *pgxpool.Pool, claimKey string) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := allocator.NewPostgresPrefixAllocator().Release(ctx, tx, claimKey); err != nil {
		t.Fatalf("release %s: %v", claimKey, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit release %s: %v", claimKey, err)
	}
}

// A child pool's carve from a NextFit pool takes the lowest free block, as
// FirstFit does, and leaves the pool's position. A NextFit carve would take
// 192.0.2.4/32. A carve that moved the position, or a claim that fell back to
// FirstFit, would give the next claim 192.0.2.1/32.
func TestAChildPoolOfANextFitPoolTakesTheLowestFreeBlock(t *testing.T) {
	db := testdb.Pool(t)
	s := newPostgresPoolStorage(t, db)
	ctx := poolCtx("tenant-a")

	parent := rootPoolObj("next-fit", "192.0.2.0/29", ipam.IPv4)
	parent.Spec.Allocation = ipam.AllocationSpec{Strategy: ipam.NextFit, MinPrefixLength: 32, MaxPrefixLength: 32}
	if err := createPool(t, s, ctx, parent); err != nil {
		t.Fatalf("create parent pool: %v", err)
	}
	poolKey := poolStorageKey("tenant-a", "next-fit")
	for _, claim := range []string{"c0", "c1", "c2", "c3"} {
		claimAddress(t, db, poolKey, "tenant-a/ipclaims/"+claim)
	}
	// 192.0.2.0/32 and 192.0.2.1/32 are free, and the position is 192.0.2.4.
	releaseAddress(t, db, "tenant-a/ipclaims/c0")
	releaseAddress(t, db, "tenant-a/ipclaims/c1")

	obj, err := s.Create(ctx, childOf("next-fit", "child", 32), nil, &metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create child pool: %v", err)
	}
	if got := obj.(*ipam.IPPool).Status.AllocatedCIDR; got != "192.0.2.0/32" {
		t.Errorf("child pool got %s, want 192.0.2.0/32, the lowest free block", got)
	}
	if got := claimAddress(t, db, poolKey, "tenant-a/ipclaims/c4"); got != "192.0.2.4/32" {
		t.Errorf("claim got %s, want 192.0.2.4/32, the position the carve left", got)
	}
}

// A pool switched to NextFit has no position, so its first search starts just
// after its highest claim. A child pool above that claim does not count: had
// it counted, the claim would get 192.0.2.4/32. FirstFit gives 192.0.2.0/32.
func TestAChildPoolDoesNotMoveTheFirstNextFitSearch(t *testing.T) {
	db := testdb.Pool(t)
	s := newPostgresPoolStorage(t, db)
	ctx := poolCtx("tenant-a")

	parent := rootPoolObj("switched", "192.0.2.0/29", ipam.IPv4)
	parent.Spec.Allocation = ipam.AllocationSpec{MinPrefixLength: 32, MaxPrefixLength: 32}
	if err := createPool(t, s, ctx, parent); err != nil {
		t.Fatalf("create parent pool: %v", err)
	}
	poolKey := poolStorageKey("tenant-a", "switched")
	for _, claim := range []string{"c0", "c1", "c2"} {
		claimAddress(t, db, poolKey, "tenant-a/ipclaims/"+claim)
	}
	obj, err := s.Create(ctx, childOf("switched", "child", 32), nil, &metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create child pool: %v", err)
	}
	if got := obj.(*ipam.IPPool).Status.AllocatedCIDR; got != "192.0.2.3/32" {
		t.Fatalf("child pool got %s, want 192.0.2.3/32", got)
	}
	// The highest claim is now 192.0.2.1/32.
	releaseAddress(t, db, "tenant-a/ipclaims/c0")
	releaseAddress(t, db, "tenant-a/ipclaims/c2")
	if _, _, err := updatePool(s, ctx, "switched", func(p *ipam.IPPool) {
		p.Spec.Allocation.Strategy = ipam.NextFit
	}); err != nil {
		t.Fatalf("switch to NextFit: %v", err)
	}

	if got := claimAddress(t, db, poolKey, "tenant-a/ipclaims/c3"); got != "192.0.2.2/32" {
		t.Errorf("claim got %s, want 192.0.2.2/32, the block after the highest claim", got)
	}
}
