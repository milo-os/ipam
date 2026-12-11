package ippool

import (
	"context"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"go.miloapis.com/ipam/internal/testdb"
	"go.miloapis.com/ipam/pkg/apis/ipam"
	"go.miloapis.com/ipam/pkg/ipamerrors"
)

// newLimitedParent stores the root pool "parent", whose limits allow blocks of
// /20 to /24.
func newLimitedParent(t *testing.T) (*AllocatingIPPoolREST, context.Context) {
	t.Helper()
	s := newPostgresPoolStorage(t, testdb.Pool(t))
	ctx := poolCtx("tenant-a")

	parent := rootPoolObj("parent", "10.171.0.0/16", ipam.IPv4)
	parent.Spec.Allocation = ipam.AllocationSpec{MinPrefixLength: 20, MaxPrefixLength: 24}
	if err := createPool(t, s, ctx, parent); err != nil {
		t.Fatalf("create root pool: %v", err)
	}
	return s, ctx
}

// expectLimitRefusal fails t unless err is the 400 PrefixLengthRejected that a
// claim gets, and it names the pool "parent" and limit.
func expectLimitRefusal(t *testing.T, err error, limit string) {
	t.Helper()
	if !apierrors.IsBadRequest(err) {
		t.Fatalf("Create returned %v, want a 400", err)
	}
	if got := ipamerrors.ReasonFor(err); got != ipamerrors.ReasonPrefixLengthRejected {
		t.Errorf("reason = %q, want %q", got, ipamerrors.ReasonPrefixLengthRejected)
	}
	for _, want := range []string{`"parent"`, limit} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q does not name %s", err.Error(), want)
		}
	}
}

// A pool's limits bound the child pools carved out of it, as they bound the
// claims on it: the refusal is the caller's 400, names the limit, and stores
// nothing. A dry-run is refused the same way.
func TestAParentsLimitsBoundItsChildPools(t *testing.T) {
	s, ctx := newLimitedParent(t)

	for _, tc := range []struct {
		name         string
		prefixLength int
		dryRun       []string
		limit        string
	}{
		{name: "too-large-dry-run", prefixLength: 19, dryRun: []string{metav1.DryRunAll}, limit: "minPrefixLength 20"},
		{name: "too-large", prefixLength: 19, limit: "minPrefixLength 20"},
		{name: "too-small-dry-run", prefixLength: 25, dryRun: []string{metav1.DryRunAll}, limit: "maxPrefixLength 24"},
		{name: "too-small", prefixLength: 25, limit: "maxPrefixLength 24"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Create(ctx, childOf("parent", tc.name, tc.prefixLength), nil, &metav1.CreateOptions{DryRun: tc.dryRun})
			expectLimitRefusal(t, err, tc.limit)
			if _, err := s.Get(ctx, tc.name, &metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Errorf("refused child pool was stored: get err = %v", err)
			}
		})
	}
}

// A child pool at either edge of its parent's limits is carved: the limits
// include their own lengths.
func TestAChildPoolAtTheEdgesOfItsParentsLimitsIsCarved(t *testing.T) {
	s, ctx := newLimitedParent(t)

	for _, child := range []*ipam.IPPool{childOf("parent", "largest", 20), childOf("parent", "smallest", 24)} {
		if err := createPool(t, s, ctx, child); err != nil {
			t.Errorf("create child pool %s: %v", child.Name, err)
		}
	}
}

// A child pool's own limits bound what is allocated from it, and say nothing
// about its size: a /24 whose limits allow /28 to /32 is carved.
func TestAChildPoolsOwnLimitsDoNotBoundItsSize(t *testing.T) {
	s, ctx := newLimitedParent(t)

	child := childOf("parent", "child", 24)
	child.Spec.Allocation = ipam.AllocationSpec{MinPrefixLength: 28, MaxPrefixLength: 32}
	if err := createPool(t, s, ctx, child); err != nil {
		t.Errorf("create child pool: %v", err)
	}
}
