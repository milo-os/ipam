package ipclaim

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"go.miloapis.com/ipam/pkg/apis/ipam"
	ipamv1alpha1 "go.miloapis.com/ipam/pkg/apis/ipam/v1alpha1"
	"go.miloapis.com/ipam/pkg/ipamerrors"
)

// setPoolLimits sets pool's minPrefixLength and maxPrefixLength in the test
// project, 0 for a limit that is not set.
func setPoolLimits(t *testing.T, db *pgxpool.Pool, pool string, minLen, maxLen int) {
	t.Helper()
	editPool(t, db, pool, func(p *ipamv1alpha1.IPPool) {
		p.Spec.Allocation.MinPrefixLength, p.Spec.Allocation.MaxPrefixLength = minLen, maxLen
	})
}

// expectOutsideLimits fails unless err is the 400 that refuses a prefix length
// and its message names the pool and the limit the claim breaks.
func expectOutsideLimits(t *testing.T, err error, pool, limit string) {
	t.Helper()
	if err == nil {
		t.Fatalf("the claim was bound; want it refused by pool %s (%s)", pool, limit)
	}
	if !apierrors.IsBadRequest(err) {
		t.Errorf("refused with %v (%T), want a 400", err, err)
	}
	if got := ipamerrors.ReasonFor(err); got != ipamerrors.ReasonPrefixLengthRejected {
		t.Errorf("reason = %q, want %q", got, ipamerrors.ReasonPrefixLengthRejected)
	}
	for _, want := range []string{fmt.Sprintf("%q", pool), limit} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q does not name %s", err.Error(), want)
		}
	}
}

// A pool's minPrefixLength and maxPrefixLength bound the blocks claimed from
// it. The limits are lengths, so the minimum is the largest block.
func TestAClaimOutsideItsPoolsLimitsIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		length int32
		limit  string
	}{
		{name: "below the minimum", length: 25, limit: "minPrefixLength 26"},
		{name: "above the maximum", length: 32, limit: "maxPrefixLength 28"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, db := newPostgresREST(t)
			setPoolLimits(t, db, "us-east", 26, 28)
			before := failures(t, reasonInvalid)

			claim := addressClaim("claim-1", "", &tc.length)
			_, err := r.Create(claimCtx(testProject), claim.DeepCopy(), nil, &metav1.CreateOptions{})
			expectOutsideLimits(t, err, "us-east", tc.limit)
			assertNothingAllocated(t, db, claim)
			if got := failures(t, reasonInvalid); got != before+1 {
				t.Errorf("ipam_allocation_failures_total{reason=%q} rose by %v, want 1", reasonInvalid, got-before)
			}
		})
	}
}

// Both limits are inclusive, and a limit that is not set bounds nothing.
func TestAClaimInsideItsPoolsLimitsIsBound(t *testing.T) {
	for _, tc := range []struct {
		name           string
		minLen, maxLen int
		bound          []int32
		refused        map[int32]string
	}{
		{
			name: "both limits", minLen: 26, maxLen: 28,
			bound:   []int32{26, 27, 28},
			refused: map[int32]string{25: "minPrefixLength 26", 29: "maxPrefixLength 28"},
		},
		{
			name: "one length", minLen: 28, maxLen: 28,
			bound:   []int32{28},
			refused: map[int32]string{27: "minPrefixLength 28", 29: "maxPrefixLength 28"},
		},
		{
			name: "a minimum only", minLen: 26,
			bound:   []int32{26, 32},
			refused: map[int32]string{25: "minPrefixLength 26"},
		},
		{
			name: "a maximum only", maxLen: 26,
			bound:   []int32{17, 26},
			refused: map[int32]string{27: "maxPrefixLength 26"},
		},
		{
			name:  "no limits",
			bound: []int32{17, 24, 32},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, db := newPostgresREST(t)
			setPoolLimits(t, db, "us-east", tc.minLen, tc.maxLen)

			for _, length := range tc.bound {
				got := create(t, r, addressClaim(fmt.Sprintf("claim-%d", length), "", &length))
				if want := fmt.Sprintf("/%d", length); !strings.HasSuffix(got.Status.AllocatedCIDR, want) {
					t.Errorf("a %s claim holds %q", want, got.Status.AllocatedCIDR)
				}
			}
			for length, limit := range tc.refused {
				_, err := r.Create(claimCtx(testProject), addressClaim(fmt.Sprintf("claim-%d", length), "", &length), nil, &metav1.CreateOptions{})
				expectOutsideLimits(t, err, "us-east", limit)
			}
		})
	}
}

// The limits bound the length the claim is bound at, wherever that length
// comes from: the class's default, or the CIDR the claim names.
func TestPoolLimitsBoundALengthTheClaimDoesNotState(t *testing.T) {
	r, db := newPostgresREST(t) // class "standard" defaults to a /24
	setPoolLimits(t, db, "us-east", 25, 28)

	_, err := r.Create(claimCtx(testProject), addressClaim("default", "", nil), nil, &metav1.CreateOptions{})
	expectOutsideLimits(t, err, "us-east", "minPrefixLength 25")

	_, err = r.Create(claimCtx(testProject), addressClaim("named", "10.0.7.0/30", nil), nil, &metav1.CreateOptions{})
	expectOutsideLimits(t, err, "us-east", "maxPrefixLength 28")

	if got := create(t, r, addressClaim("named", "10.0.7.0/28", nil)).Status.AllocatedCIDR; got != "10.0.7.0/28" {
		t.Errorf("a named block inside the limits = %q, want 10.0.7.0/28", got)
	}

	setPoolLimits(t, db, "us-east", 24, 28)
	create(t, r, addressClaim("default", "", nil))
}

// A server-side dry-run answers as the create would.
func TestADryRunClaimOutsideItsPoolsLimitsIsRefused(t *testing.T) {
	r, db := newPostgresREST(t)
	setPoolLimits(t, db, "us-east", 26, 28)

	_, err := r.Create(claimCtx(testProject), addressClaim("claim-1", "", int32p(25)), nil,
		&metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
	expectOutsideLimits(t, err, "us-east", "minPrefixLength 26")
}

// A pool whose limits refuse a claim is passed over for one that takes it,
// whatever the class's strategy prefers, as a pool for another location is.
func TestAPoolThatRefusesAClaimsLengthIsPassedOver(t *testing.T) {
	r, db := newPostgresREST(t)
	// Pools fill in name order, so "us-east" is tried before "us-west".
	setPoolLimits(t, db, "us-east", 28, 28)
	seedNamedPool(t, db, "us-west", "10.1.0.0/16", "standard")
	setPoolLimits(t, db, "us-west", 24, 26)

	for _, tc := range []struct {
		claim *ipam.IPClaim
		pool  string
	}{
		{claim: addressClaim("default", "", nil), pool: "us-west"},
		{claim: addressClaim("large", "", int32p(26)), pool: "us-west"},
		{claim: addressClaim("small", "", int32p(28)), pool: "us-east"},
		{claim: addressClaim("named", "10.1.7.0/26", nil), pool: "us-west"},
	} {
		if got := create(t, r, tc.claim).Status.PoolRef; got == nil || got.Name != tc.pool {
			t.Errorf("claim %s drew from %v, want %s", tc.claim.Name, got, tc.pool)
		}
	}

	// No pool takes a /27, so the pool the claim would have had refuses it.
	_, err := r.Create(claimCtx(testProject), addressClaim("neither", "", int32p(27)), nil, &metav1.CreateOptions{})
	expectOutsideLimits(t, err, "us-east", "minPrefixLength 28")

	// A pool that takes the length does not hold the address, so the claim is
	// refused by the pool that does.
	_, err = r.Create(claimCtx(testProject), addressClaim("elsewhere", "10.0.7.0/26", nil), nil, &metav1.CreateOptions{})
	expectOutsideLimits(t, err, "us-east", "minPrefixLength 28")
}

// A pool that backs a chain hands out the blocks the chain's classes carve, so
// its limits bound those: a carve takes space from the pool as a claim does.
// The refusal names the block the chain carves, which is not the claim's own
// length.
func TestAPoolsLimitsBoundTheCarvesOfAChain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		claim *ipam.IPClaim
	}{
		{name: "block claim", claim: endpointClaim("claim-1", "net-a", "loc-1")},
		{name: "range claim", claim: rangeClaim("claim-1", "net-a")},
		{name: "range claim naming its range", claim: func() *ipam.IPClaim {
			c := rangeClaim("claim-1", "net-a")
			c.Spec.Address = "fd20:1000:a::/48"
			return c
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, db := newTenantREST(t) // the chain's root carves a /48
			setPoolLimits(t, db, "tenant-root", 52, 56)

			_, err := r.Create(claimCtx(testProject), tc.claim.DeepCopy(), nil, &metav1.CreateOptions{})
			expectOutsideLimits(t, err, "tenant-root", "/48 is less than minPrefixLength 52")
			if n := countPoolsProvisionedBy(t, db, "tenant-vpc"); n != 0 {
				t.Errorf("a refused claim provisioned %d pools, want 0", n)
			}

			setPoolLimits(t, db, "tenant-root", 48, 48)
			create(t, r, tc.claim.DeepCopy())
		})
	}
}

// A chain carves from a pool whose limits allow its root's block, passing over
// one whose limits do not.
func TestAChainPassesOverAPoolThatRefusesItsCarve(t *testing.T) {
	r, db := newTenantREST(t)
	// Pools fill in name order, so "tenant-narrow" is tried before "tenant-root".
	seedNamedPool(t, db, "tenant-narrow", "fd20:2000::/36", "tenant-vpc")
	editPool(t, db, "tenant-narrow", func(p *ipamv1alpha1.IPPool) {
		p.Spec.IPFamily, p.Status.IPFamily = ipamv1alpha1.IPv6, ipamv1alpha1.IPv6
		p.Spec.Allocation.MinPrefixLength, p.Spec.Allocation.MaxPrefixLength = 52, 56
	})

	got := create(t, r, rangeClaim("vpc-a", "net-a"))
	mustContain(t, "fd20:1000::/36", got.Status.AllocatedCIDR)

	got = create(t, r, endpointClaim("ep-b", "net-b", "loc-1"))
	mustContain(t, "fd20:1000::/36", got.Status.AllocatedCIDR)
}

// A claim whose chain already has its pools carves nothing out of the pool at
// the top, so that pool's limits do not bear on it. The pool the claim draws
// from is the one that bounds it.
func TestLimitsSetAboveAProvisionedChainRefuseNoClaim(t *testing.T) {
	r, db := newTenantREST(t)
	first := create(t, r, endpointClaim("ep-1", "net-a", "loc-1"))

	setPoolLimits(t, db, "tenant-root", 52, 56)
	create(t, r, endpointClaim("ep-2", "net-a", "loc-1"))
	create(t, r, rangeClaim("vpc-a", "net-a"))

	_, err := r.Create(claimCtx(testProject), endpointClaim("ep-3", "net-b", "loc-1"), nil, &metav1.CreateOptions{})
	expectOutsideLimits(t, err, "tenant-root", "minPrefixLength 52")

	setPoolLimits(t, db, first.Status.PoolRef.Name, 112, 128)
	_, err = r.Create(claimCtx(testProject), endpointClaim("ep-4", "net-a", "loc-1"), nil, &metav1.CreateOptions{})
	expectOutsideLimits(t, err, first.Status.PoolRef.Name, "minPrefixLength 112")
}

// Limits bound new allocations. A claim already bound outside them keeps its
// block: an update of it, a repeated create and a recreate under reclaimPolicy
// Retain all leave the block where it is.
func TestABoundClaimOutsideNewLimitsKeepsItsBlock(t *testing.T) {
	r, _, db := newLifecycleREST(t, ipamv1alpha1.ReclaimRetain)
	ctx := claimCtx(testProject)

	bound := create(t, r, addressClaim("bound", "", nil))
	retained := retainAndDelete(t, r, ctx, addressClaim("retained", "", nil))
	setPoolLimits(t, db, "us-east", 28, 28)

	edited := getClaim(t, r, "bound")
	edited.Labels = map[string]string{"edited": "yes"}
	updated, created := upsert(t, r, edited, false)
	if created || updated.Status.Phase != ipam.ClaimBound || updated.Status.AllocatedCIDR != bound.Status.AllocatedCIDR {
		t.Errorf("after an update the claim is %s at %q, want Bound at %q", updated.Status.Phase, updated.Status.AllocatedCIDR, bound.Status.AllocatedCIDR)
	}
	if updated.Labels["edited"] != "yes" {
		t.Error("the update was not stored")
	}

	_, err := r.Create(ctx, addressClaim("bound", "", nil), nil, &metav1.CreateOptions{})
	if got := ipamerrors.ReasonFor(err); got != ipamerrors.ReasonClaimExists {
		t.Errorf("a repeated create returned %v, want reason %q", err, ipamerrors.ReasonClaimExists)
	}

	if got := create(t, r, addressClaim("retained", "", nil)).Status.AllocatedCIDR; got != retained {
		t.Errorf("a recreated claim holds %q, want the %q it retained", got, retained)
	}

	_, err = r.Create(ctx, addressClaim("new", "", nil), nil, &metav1.CreateOptions{})
	expectOutsideLimits(t, err, "us-east", "minPrefixLength 28")
}
