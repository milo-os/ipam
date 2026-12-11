package allocator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"go.miloapis.com/ipam/internal/allocation"
	"go.miloapis.com/ipam/internal/metrics"
	"go.miloapis.com/ipam/pkg/apis/ipam"
	ipamv1alpha1 "go.miloapis.com/ipam/pkg/apis/ipam/v1alpha1"
)

// ErrNoOfferingPool is returned when no pool serves a claim of this class.
var ErrNoOfferingPool = errors.New("ipam: no pool offers this class")

// DiscoverPool returns the key of the pool a claim of this class allocates
// from.
//
// Pools offer the ROOT of the class's parent chain, not the leaf. A leaf binds
// an allocation out of what its ancestry provisions, so an operator backs the
// chain once at the top rather than once per class hanging off it.
//
// It chooses for a block of the root's default length, as DiscoverPoolFor
// says. For a class with no parent, that is the class's own default, so a
// claim that states another length resolves through BeginChainLookup.
func DiscoverPool(ctx context.Context, tx Querier, class *ResolvedClass, claimScope map[string]ipam.ScopeRef) (string, error) {
	return DiscoverPoolFor(ctx, tx, class, claimScope, nil)
}

// DiscoverPoolFor is DiscoverPool for a claim that may name its block. With
// want set, only a pool containing the whole block is a candidate, and the
// class's strategy breaks ties among those: a claim adopting an address in use
// has to land in the pool that holds it, not in whichever pool the strategy
// prefers. No offering pool containing it is ErrAddressOutsidePool, naming the
// pools that were checked.
//
// A pool whose limits refuse a block of the root's default length, the block
// that the chain's root carves, is passed over for one that allows it.
func DiscoverPoolFor(ctx context.Context, tx Querier, class *ResolvedClass, claimScope map[string]ipam.ScopeRef, want *net.IPNet) (string, error) {
	defer metrics.ObserveQuery("discover_pool", time.Now())

	root, err := chainRoot(ctx, tx, class)
	if err != nil {
		return "", err
	}
	offered, err := offeringPools(ctx, tx, root)
	if err != nil {
		return "", err
	}
	return pickOfferingPool(class, claimScope, want, defaultLength(root), offered)
}

// pickOfferingPool is the half of DiscoverPoolFor that reads nothing: the
// choice among the pools offering the chain's root, for a block of prefixLen
// bits.
func pickOfferingPool(class *ResolvedClass, claimScope map[string]ipam.ScopeRef, want *net.IPNet, prefixLen int, offered []offeringPool) (string, error) {
	var candidates []offeringPool
	for _, c := range offered {
		// The one filter that depends on the claim rather than on the class.
		if !poolServesScope(&c.pool, claimScope) {
			continue
		}
		candidates = append(candidates, c)
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("%w: class %q in project %q", ErrNoOfferingPool, class.Name, class.Project)
	}
	if want != nil {
		var err error
		if candidates, err = poolsContaining(candidates, *want); err != nil {
			return "", fmt.Errorf("%w (class %q)", err, class.Name)
		}
	}
	candidates = poolsAllowing(candidates, prefixLen)

	best := 0
	for i := 1; i < len(candidates); i++ {
		if preferPool(class.Spec.Strategy, &candidates[i].pool, &candidates[best].pool) {
			best = i
		}
	}
	return candidates[best].key, nil
}

// poolsContaining narrows candidates to the pools whose range contains want.
func poolsContaining(candidates []offeringPool, want net.IPNet) ([]offeringPool, error) {
	var out []offeringPool
	checked := make([]string, 0, len(candidates))
	for _, c := range candidates {
		parents, err := parsePoolCIDR(&c.pool)
		if err != nil {
			// A pool whose range does not parse holds no address; the claim
			// cannot land in it either way.
			continue
		}
		checked = append(checked, fmt.Sprintf("%s (%s)", c.pool.Name, parentsString(parents)))
		if allocation.IsBlockAvailable(parents, nil, want) {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: %s is in none of the pools offering it: %s",
			ErrAddressOutsidePool, want.String(), strings.Join(checked, ", "))
	}
	return out, nil
}

// poolsAllowing narrows candidates to the pools whose limits allow a block of
// prefixLen bits. When none does, it leaves them as they are: the refusal is
// the allocation's, under the lock of the pool chosen (checkPoolLimits). It
// cannot be discovery's, because a claim whose chain already has its pools
// takes no block from the pool discovery finds.
func poolsAllowing(candidates []offeringPool, prefixLen int) []offeringPool {
	var out []offeringPool
	for i := range candidates {
		if checkPoolLimits(&candidates[i].pool, prefixLen) == nil {
			out = append(out, candidates[i])
		}
	}
	if len(out) == 0 {
		return candidates
	}
	return out
}

// defaultLength is the length of class's block when a claim states none, which
// is also the length of the pools class provisions. It is 0 for a class that
// settles none, and allocating under that class is refused for it.
func defaultLength(class *ResolvedClass) int {
	prefixLen, err := EffectivePrefixLength(class.IPClass, nil)
	if err != nil {
		return 0
	}
	return prefixLen
}

// chainRoot returns the class whose pools back the chain: the furthest ancestor,
// or the class itself when it has no parent.
func chainRoot(ctx context.Context, tx Querier, leaf *ResolvedClass) (*ResolvedClass, error) {
	ancestry, err := LoadAncestry(ctx, tx, leaf)
	if err != nil {
		return nil, err
	}
	if len(ancestry) == 0 {
		return leaf, nil
	}
	return ancestry[len(ancestry)-1], nil
}

type offeringPool struct {
	key  string
	pool ipamv1alpha1.IPPool
}

// offeringPools lists the pools published to a class, filtered by everything
// that depends only on the class: the project that may back it, and the address
// family it hands out.
//
// A pool may only back a class in the project holding that class's definition.
// The offer table keys on class NAME alone, so without the project restriction
// a pool in any project could publish itself to the name "backbone" and serve
// claims of somebody else's class.
func offeringPools(ctx context.Context, tx Querier, class *ResolvedClass) ([]offeringPool, error) {
	rows, err := tx.Query(ctx, offeringPoolsSQL, offeringPoolsArgs(class)...)
	return scanOfferingPools(rows, err, class)
}

const offeringPoolsSQL = `SELECT o.pool_key, obj.data
	   FROM ipam_pool_class_offer o
	   JOIN ipam_objects obj ON obj.key = o.pool_key
	  WHERE o.class_name = $1
	    AND ipam_data_to_jsonb(obj.data) ->> 'kind' = 'IPPool'
	    AND obj.key LIKE $2
	  ORDER BY o.pool_key`

func offeringPoolsArgs(class *ResolvedClass) []any {
	return []any{class.Name, resourceKeyPrefixFor(class.Project, "ippools") + "%"}
}

// scanOfferingPools reads the rows offeringPoolsSQL returns, however it was
// sent; err is the error sending it returned.
func scanOfferingPools(rows pgx.Rows, err error, class *ResolvedClass) ([]offeringPool, error) {
	if err != nil {
		return nil, fmt.Errorf("list pools offering class %q: %w", class.Name, err)
	}
	defer rows.Close()

	var out []offeringPool
	for rows.Next() {
		var key string
		var data []byte
		if err := rows.Scan(&key, &data); err != nil {
			return nil, fmt.Errorf("scan pool row: %w", err)
		}
		var pool ipamv1alpha1.IPPool
		if err := json.Unmarshal(data, &pool); err != nil {
			return nil, fmt.Errorf("decode pool %q: %w", key, err)
		}
		if effectivePoolFamily(&pool) != string(class.Spec.IPFamily) {
			continue
		}
		out = append(out, offeringPool{key: key, pool: pool})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pool rows: %w", err)
	}
	return out, nil
}

// poolServesScope reports whether a pool's declared scope is satisfied by the
// claim's.
//
// A pool states the roles it is specific to. A claim must name the same object
// for each: a pool for location "lon1" serves only claims in lon1. Roles the
// pool does not state are unconstrained, so a pool with no scope serves every
// claim of its class.
func poolServesScope(pool *ipamv1alpha1.IPPool, claimScope map[string]ipam.ScopeRef) bool {
	for role, declared := range pool.Spec.Scope {
		got, ok := claimScope[role]
		if !ok {
			return false
		}
		if got.APIGroup != declared.APIGroup || got.Kind != declared.Kind || got.Name != declared.Name {
			return false
		}
	}
	return true
}

// preferPool reports whether candidate beats best under the class's strategy.
func preferPool(strategy ipamv1alpha1.PoolSelectionStrategy, candidate, best *ipamv1alpha1.IPPool) bool {
	if strategy == ipamv1alpha1.PoolLeastUtilized {
		return candidate.Status.UtilizationPercent < best.Status.UtilizationPercent
	}
	// First by key order, which offeringPools already sorted by. Deterministic
	// across callers, and it lets an operator steer allocation by naming pools
	// in the order they want them filled.
	return false
}
