package ippool

import (
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/registry/rest"

	"go.miloapis.com/ipam/internal/testdb"
	"go.miloapis.com/ipam/pkg/apis/ipam"
)

// withAllocation sets the pool's strategy and limits, 0 for a limit that is
// not set.
func withAllocation(p *ipam.IPPool, strategy ipam.AllocationStrategy, minLen, maxLen int) *ipam.IPPool {
	p.Spec.Allocation = ipam.AllocationSpec{Strategy: strategy, MinPrefixLength: minLen, MaxPrefixLength: maxLen}
	return p
}

// expectOneSizeRefusal fails t unless err is a 422 Invalid on spec.allocation
// that states NextFit's rule.
func expectOneSizeRefusal(t *testing.T, err error) {
	t.Helper()
	if !apierrors.IsInvalid(err) {
		t.Fatalf("returned %v, want 422 Invalid", err)
	}
	var status apierrors.APIStatus
	if !errors.As(err, &status) || status.Status().Details == nil {
		t.Fatalf("422 %v carries no causes", err)
	}
	for _, cause := range status.Status().Details.Causes {
		if cause.Field != "spec.allocation" {
			continue
		}
		for _, want := range []string{"NextFit", "minPrefixLength", "maxPrefixLength", "set and equal"} {
			if !strings.Contains(cause.Message, want) {
				t.Errorf("message %q does not state the rule: no %q", cause.Message, want)
			}
		}
		return
	}
	t.Errorf("422 %v has no cause on spec.allocation", err)
}

// A NextFit pool gives out one block size, so IPAM refuses a create unless
// the pool sets both limits to the same value.
func TestANextFitPoolIsCreatedOnlyWithOneBlockSize(t *testing.T) {
	s := newPostgresPoolStorage(t, testdb.Pool(t))
	ctx := poolCtx("tenant-a")

	for _, tc := range []struct {
		name, cidr     string
		minLen, maxLen int
	}{
		{"limits-differ", "10.62.0.0/24", 24, 28},
		{"no-minimum", "10.62.1.0/24", 0, 28},
		{"no-maximum", "10.62.2.0/24", 28, 0},
		{"no-limits", "10.62.3.0/24", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := createPool(t, s, ctx, withAllocation(rootPoolObj(tc.name, tc.cidr, ipam.IPv4), ipam.NextFit, tc.minLen, tc.maxLen))
			expectOneSizeRefusal(t, err)
			if _, err := s.Get(ctx, tc.name, &metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Errorf("refused pool was stored: get err = %v", err)
			}
		})
	}

	if err := createPool(t, s, ctx, withAllocation(rootPoolObj("one-size", "10.62.4.0/24", ipam.IPv4), ipam.NextFit, 32, 32)); err != nil {
		t.Errorf("a NextFit pool of /32 blocks was refused: %v", err)
	}
}

// The rule holds on update too. IPAM refuses a write that leaves or puts a
// pool on NextFit with limits that differ, or with one unset. A write that also
// sets the pool back to FirstFit passes, so an operator leaves NextFit in one
// step.
func TestANextFitPoolKeepsOneBlockSizeOnUpdate(t *testing.T) {
	s := newPostgresPoolStorage(t, testdb.Pool(t))
	ctx := poolCtx("tenant-a")

	if err := createPool(t, s, ctx, withAllocation(rootPoolObj("next", "10.62.2.0/24", ipam.IPv4), ipam.NextFit, 32, 32)); err != nil {
		t.Fatalf("create NextFit pool: %v", err)
	}
	if err := createPool(t, s, ctx, withAllocation(rootPoolObj("first", "10.62.3.0/24", ipam.IPv4), ipam.FirstFit, 24, 28)); err != nil {
		t.Fatalf("create FirstFit pool: %v", err)
	}
	update := func(name string, strategy ipam.AllocationStrategy, minLen, maxLen int) error {
		t.Helper()
		obj, err := s.Get(ctx, name, &metav1.GetOptions{})
		if err != nil {
			t.Fatalf("Get %s: %v", name, err)
		}
		p := withAllocation(obj.(*ipam.IPPool).DeepCopy(), strategy, minLen, maxLen)
		_, _, err = s.Update(ctx, name, rest.DefaultUpdatedObjectInfo(p),
			nil, rest.ValidateAllObjectUpdateFunc, false, &metav1.UpdateOptions{})
		return err
	}

	for _, tc := range []struct {
		name           string
		pool           string
		minLen, maxLen int
	}{
		{"limits-differ", "next", 28, 32},
		{"minimum-unset", "next", 0, 32},
		{"maximum-unset", "next", 32, 0},
		{"switch-to-next-fit-limits-differ", "first", 24, 28},
		{"switch-to-next-fit-minimum-unset", "first", 0, 28},
		{"switch-to-next-fit-maximum-unset", "first", 24, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectOneSizeRefusal(t, update(tc.pool, ipam.NextFit, tc.minLen, tc.maxLen))
		})
	}

	if err := update("next", ipam.FirstFit, 28, 32); err != nil {
		t.Errorf("leaving NextFit and widening the limits in one write was refused: %v", err)
	}
}
