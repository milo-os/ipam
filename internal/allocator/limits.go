package allocator

import (
	"errors"
	"fmt"
	"net"

	ipamv1alpha1 "go.miloapis.com/ipam/pkg/apis/ipam/v1alpha1"
)

// ErrPrefixLengthOutsideLimits is returned when a block's length is outside the
// limits of the pool it would come from.
var ErrPrefixLengthOutsideLimits = errors.New("ipam: prefix length is outside the pool's limits")

// checkPoolLimits refuses a block of prefixLen bits that pool's
// spec.allocation.minPrefixLength or maxPrefixLength does not allow. A limit
// of 0 is not set.
//
// The message gives the block as /prefixLen, not as a claim's prefixLength,
// because the block can be a level that a chain carves for the claim.
func checkPoolLimits(pool *ipamv1alpha1.IPPool, prefixLen int) error {
	limits := pool.Spec.Allocation
	switch {
	case limits.MinPrefixLength > 0 && prefixLen < limits.MinPrefixLength:
		return fmt.Errorf("%w: /%d is less than minPrefixLength %d of pool %q",
			ErrPrefixLengthOutsideLimits, prefixLen, limits.MinPrefixLength, pool.Name)
	case limits.MaxPrefixLength > 0 && prefixLen > limits.MaxPrefixLength:
		return fmt.Errorf("%w: /%d is greater than maxPrefixLength %d of pool %q",
			ErrPrefixLengthOutsideLimits, prefixLen, limits.MaxPrefixLength, pool.Name)
	}
	return nil
}

// parentsIfAllowed is parsePoolCIDR for a new block of prefixLen bits, if
// pool's limits allow the block: it refuses one they do not. A claim and a
// carve each take their block through it, under the pool's lock, so the two
// share one check.
func parentsIfAllowed(pool *ipamv1alpha1.IPPool, prefixLen int) ([]net.IPNet, error) {
	if err := checkPoolLimits(pool, prefixLen); err != nil {
		return nil, err
	}
	return parsePoolCIDR(pool)
}
