package allocator

// The NextFit order: a claim gets the block after the last one its pool gave,
// and the order wraps at the end of the range, so a freed block goes back into
// use last (milo-os/ipam#241, docs/enhancements/241-next-address-order.md).

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/jackc/pgx/v5"

	"go.miloapis.com/ipam/internal/allocation"
)

// readPositionSQL reads the address a NextFit search of one space starts from.
// It takes no lock: every writer of a position holds the pool's lock first.
const readPositionSQL = `SELECT host(next_address) FROM ipam_pool_next_address
	  WHERE pool_key = $1 AND scope_digest = $2`

// writePositionSQL records the address the next NextFit search of one space
// starts from.
const writePositionSQL = `INSERT INTO ipam_pool_next_address (pool_key, scope_digest, next_address)
	 VALUES ($1, $2, $3::inet)
	 ON CONFLICT (pool_key, scope_digest)
	 DO UPDATE SET next_address = EXCLUDED.next_address, updated_at = NOW()`

// positionRead is what readPositionSQL returned: the position, or that there is
// no row yet.
type positionRead struct {
	found bool
	next  net.IP
}

// scanPosition reads readPositionSQL's row, however it was sent.
func scanPosition(row pgx.Row, poolKey string) (positionRead, error) {
	var text string
	if err := row.Scan(&text); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return positionRead{}, nil
		}
		return positionRead{}, fmt.Errorf("read next address of %q: %w", poolKey, err)
	}
	// A value that does not parse leaves the position nil: search from the
	// start of the range. Any position is safe, because the search wraps.
	return positionRead{found: true, next: net.ParseIP(text)}, nil
}

// searchRead is what a claim's search starts from, read with the pool's lock.
type searchRead struct {
	floor    floorRead
	position positionRead
}

// searchWrites are the writes a claim's search earned. writeAllocation sends
// them with the claim's other writes, so they commit or roll back with it.
type searchWrites struct {
	raise *floorRaise // the floor's raise, or nil
	next  net.IP      // the NextFit position for the next search, or nil
}

// raises reports whether the search earned a floor raise to write. A raise
// with no next address writes nothing (see floorRaise.statement).
func (w searchWrites) raises() bool {
	return w.raise != nil && w.raise.next != nil
}

// findNextFitBlock is findClaimBlock for a NextFit pool.
//
// The first search runs from the position to the end of the range. It did not
// walk the addresses below the position, so it does not raise the floor. When
// it finds nothing, the order wraps: the second search runs from the floor, as
// a FirstFit search does, and raises the floor as FirstFit does. Either way
// the next position is the address after the block given.
func findNextFitBlock(ctx context.Context, tx pgx.Tx, poolKey, scopeDigest string, parents []net.IPNet, prefixLen int, read searchRead) (*net.IPNet, searchWrites, error) {
	start, err := nextFitStart(ctx, tx, poolKey, scopeDigest, parents, read.position)
	if err != nil {
		return nil, searchWrites{}, err
	}
	cidr, _, err := boundedFirstFit(ctx, tx, poolKey, scopeDigest, parents, prefixLen, start)
	if err == nil {
		return cidr, searchWrites{next: allocation.AddressAfter(*cidr, parents)}, nil
	}
	if !errors.Is(err, allocation.ErrPoolExhausted) {
		return nil, searchWrites{}, err
	}
	cidr, raise, err := firstFitClaimBlock(ctx, tx, poolKey, scopeDigest, parents, prefixLen, read.floor)
	if err != nil {
		return nil, searchWrites{}, err
	}
	return cidr, searchWrites{raise: raise, next: allocation.AddressAfter(*cidr, parents)}, nil
}

// nextFitStart is where the first NextFit search starts: the position, or with
// no row, just after the highest claim of the space. With no claim either, it
// is nil, the start of the range.
//
// Reservations and carves do not count, because the order does not give them.
// A reservation at the end of the range would send the search back to the
// start.
func nextFitStart(ctx context.Context, tx pgx.Tx, poolKey, scopeDigest string, parents []net.IPNet, position positionRead) (net.IP, error) {
	if position.found {
		return position.next, nil
	}
	highest, found, err := highestClaim(ctx, tx, poolKey, scopeDigest)
	if err != nil || !found {
		return nil, err
	}
	return allocation.AddressAfter(highest, parents), nil
}

// highestClaim returns the highest block a claim holds in the space. It reads
// idx_ipam_cidr_alloc_pool_addr backwards and stops at the first claim of the
// space. The index carries purpose and scope_digest, so the filter on them
// reads the index alone.
//
// A child pool made with spec.parentPoolRef holds a row of purpose 'Claim'
// too. It is a carve, so it does not count: its allocation_key names an
// IPPool object, the test 002_class_model.sql tells a carve from a claim by.
// The index does not carry allocation_key, so each row of purpose 'Claim' the
// read reaches costs a read of its table row and a probe of ipam_objects. The
// read runs only for a space with no position row, so no new index is needed.
func highestClaim(ctx context.Context, tx pgx.Tx, poolKey, scopeDigest string) (net.IPNet, bool, error) {
	blocks, err := queryAllocationCIDRs(ctx, tx,
		`SELECT host(a.allocated_cidr) || '/' || masklen(a.allocated_cidr)
		   FROM ipam_cidr_allocations a
		  WHERE a.pool_key = $1 AND a.purpose = 'Claim' AND a.scope_digest = $2
		    AND NOT EXISTS (SELECT 1 FROM ipam_objects o
		                     WHERE o.key = a.allocation_key AND o.kind = 'IPPool')
		  ORDER BY a.allocated_cidr DESC
		  LIMIT 1`,
		poolKey, scopeDigest)
	if err != nil || len(blocks) == 0 {
		return net.IPNet{}, false, err
	}
	return blocks[0], true, nil
}
