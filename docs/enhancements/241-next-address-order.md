---
status: provisional
stage: alpha
latest-milestone: "v0.x"
tracking-issue: milo-os/ipam#241
---

# A Freed Address Goes Back Into Use Last

- [Summary](#summary)
- [Problem Statement](#problem-statement)
- [Current Behaviour](#current-behaviour)
  - [FirstFit gives the freed block to the next claim](#firstfit-gives-the-freed-block-to-the-next-claim)
  - [The other strategies do the same](#the-other-strategies-do-the-same)
- [How the Order Behaves](#how-the-order-behaves)
  - [A freed block waits for the position](#a-freed-block-waits-for-the-position)
  - [The order wraps at the end of the pool](#the-order-wraps-at-the-end-of-the-pool)
  - [Two replicas](#two-replicas)
  - [IPv6](#ipv6)
  - [Blocks of more than one size fragment a pool](#blocks-of-more-than-one-size-fragment-a-pool)
- [Proposal](#proposal)
  - [1. A fourth allocation strategy, NextFit](#1-a-fourth-allocation-strategy-nextfit)
  - [2. The position is a row per pool and address space](#2-the-position-is-a-row-per-pool-and-address-space)
  - [3. The search runs under the pool lock](#3-the-search-runs-under-the-pool-lock)
  - [4. One block size only](#4-one-block-size-only)
- [API Changes](#api-changes)
- [Alternatives Considered](#alternatives-considered)
- [Migration and Compatibility](#migration-and-compatibility)
- [Test Plan](#test-plan)
- [Open Questions](#open-questions)

## Summary

Today a claim gets the lowest free block of its pool. When a claim is deleted, its block is usually the lowest free block, so the next claim gets it. For a public address, this is a risk. Copies of the address outside the service still send traffic to it, and that traffic then reaches the new holder.

This document proposes a fourth allocation strategy, `NextFit`. A `NextFit` pool gives out the block after the last one that it gave. At the end of the pool, it starts again at the start and skips the held blocks. A freed block comes back only when the order reaches it again.

The position is a row per pool and address space, in a new table beside `ipam_pool_search_floor`. The allocator reads and writes the row under the pool lock that every claim takes now. A pool can use `NextFit` only when it gives out one block size.

`NextFit` promises an order, not a time, and a full pool gives no wait ([The order wraps at the end of the pool](#the-order-wraps-at-the-end-of-the-pool)). A pool that runs near full, as scarce public IPv4 pools can, gets the least from the order, so `NextFit` alone is not a complete fix for [milo-os/ipam#241](https://github.com/milo-os/ipam/issues/241). A guarantee in time needs a hold: the retention lease of [milo-os/ipam#107](https://github.com/milo-os/ipam/issues/107) gives one to the last holder, in classes whose claims retain their address.

## Problem Statement

A public address does not stay inside the service. Its holder copies it into Domain Name System (DNS) records, allow lists and client configuration that IPAM cannot see. When the holder deletes its claim, these copies stay.

If IPAM gives the address to a new holder soon, the copies send their traffic to the new holder. The new holder can also get a certificate for a name that still points at the address. The common ACME (Automatic Certificate Management Environment) checks ask the machine at the address. [RFC 8555](https://www.rfc-editor.org/rfc/rfc8555.txt) warns: "The use of hosting providers is a particular risk for ACME validation." [Cloud Strife (NDSS 2018)](https://www.ndss-symposium.org/wp-content/uploads/2018/02/ndss2018_06A-4_Borgolte_paper.pdf) showed this attack on a public cloud.

IPAM cannot know when the last copy is gone. It controls one thing: the order in which it gives out free blocks. Today a freed block goes first. It must go last.

## Current Behaviour

### FirstFit gives the freed block to the next claim

A claim runs the bounded first-fit search ([`findClaimBlock`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocator/prefix.go#L163-L180)). The search starts at the search floor ([`migrations/002_class_model.sql:938-940`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/migrations/002_class_model.sql#L938-L940)):

> The floor is the lowest address in this pool, in this address space, that the service believes could still be free.

Every delete lowers the floor to the freed block ([`ipam_lower_search_floor`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/migrations/002_class_model.sql#L1019-L1048)). So the next search starts at the freed block, and the next claim gets it. [milo-os/ipam#241](https://github.com/milo-os/ipam/issues/241) reproduces this at `main`: three claims of one address each, one release, and the fourth claim gets the freed address.

[`TestReleasingBelowTheFloorMakesTheSpaceReachableAgain`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocator/boundedsearch_postgres_test.go#L85-L104) requires this behaviour of `FirstFit`. It is correct for `FirstFit`, and this proposal keeps it.

### The other strategies do the same

`BestFit` takes the smallest free region that fits. A freed single address is a region of one address, so `BestFit` gives it out first. `LeastUtilized` chooses between parent ranges. Inside one range, it takes the first candidate, which is the lowest free block ([`selectBlock`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocation/allocate.go#L309-L325)).

## How the Order Behaves

The examples use the documentation ranges of RFC 5737 and RFC 3849. Each pool reserves nothing, as a pool does by default, so its first address is given like any other. Each pool gives out single addresses, except where a section says otherwise.

A pool can withhold addresses at its edges with `spec.reservations`. Each reserved address becomes a row that every search skips ([`materialiseReservations`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocator/reservations.go#L33-L48)). So a reservation moves the addresses in the examples, but it does not change the order.

### A freed block waits for the position

The pool is `192.0.2.0/29`. Five claims, A to E, get `.0` to `.4`. Then C releases `.2`.

| Next claim | `FirstFit` gives | `NextFit` gives |
|---|---|---|
| F | `.2`, the freed address | `.5` |
| G | `.5` | `.6` |
| H | `.6` | `.7`, the last address of the pool. The position goes back to the start |
| I | `.7` | `.2`, after the order passed the end of the pool |

With `FirstFit`, the next claim gets the freed address. With `NextFit`, the freed address goes to the fourth claim, after the other free addresses.

### The order wraps at the end of the pool

At the end of the pool, the search starts again at the start and skips the held blocks. A freed block comes back when the position reaches it again. So the wait has no fixed length:

- An address that is freed just after it was given waits for almost one full pass of the pool.
- An address that its holder kept for most of a pass can be freed just ahead of the position. The next claim then gets it, in both orders.
- A full pool gives no wait. Its only free block is the block that was just freed.

So `NextFit` promises an order, not a time. The wait grows with the free space of the pool, and it falls as the rate of claims rises. A tenant that creates and deletes claims in a loop moves the position one block per loop, so quota and rate limits, not the order, bound how fast it reaches a freed block.

### Two replicas

IPAM runs two replicas ([`config/base/deployment.yaml:12`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/config/base/deployment.yaml#L12)). Every claim locks the pool row first ([`lockPoolSQL`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocator/prefix.go#L889)). So the claims on one pool run one at a time, whichever replica serves them. The second claim reads the position that the first claim wrote.

In the pool `192.0.2.0/28`, A, B, C and E hold `.0`, `.1`, `.2` and `.4`, and the position is `.5`. F claims through one replica, and G claims through the other at the same moment. F gets `.5`, and G gets `.6`.

### IPv6

The order needs no change for IPv6. A `/64` holds 2^64 addresses, so the position does not come back to the start in practice. A freed IPv6 address then does not come back at all.

In the pool `2001:db8:0:1000::/64`, three claims hold the first three addresses, `2001:db8:0:1000::` to `2001:db8:0:1000::2`. Then five short-lived claims are made and deleted, one after the other. With `FirstFit`, each of the five gets `2001:db8:0:1000::3`, and the next long-lived claim gets it too. With `NextFit`, the five get `::3` to `::7`, and the next claim gets `::8`.

### Blocks of more than one size fragment a pool

`NextFit` leaves the gaps behind the position and gives new blocks ahead of it. In a pool that gives out blocks of more than one size, the gaps stay, and a large claim can find no whole block.

In the pool `198.51.100.0/27`, sixteen claims take `.0` to `.15`, one address each. Every second claim releases its address. Then twelve new claims take one address each, and both orders have 12 free addresses. Then a claim asks for a `/29`, a block of eight addresses:

- `FirstFit` filled the gaps first, so `.24` to `.31` are free. It gives `198.51.100.24/29`.
- `NextFit` left the gaps and took `.16` to `.27`. Its largest free block holds four addresses, so it refuses the claim.

When the oldest claim always releases first, the held blocks stay in one run, and this refusal does not occur. Claims end in any order, so a pool of mixed sizes cannot rely on that.

[milo-os/ipam#197](https://github.com/milo-os/ipam/issues/197) describes this refusal, and no alert fires for it.

In a pool of one block size, every block is aligned to the same size, so the free space is a set of whole slots. Such a pool refuses a claim only when it has no whole free slot, in either order. So `NextFit` is for pools of one block size only.

## Proposal

### 1. A fourth allocation strategy, NextFit

[`AllocationStrategy`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/pkg/apis/ipam/v1alpha1/types.go#L47-L61) gains `NextFit`. Next fit is the classic name for a first-fit search that starts where the last search stopped.

[Kea](https://kea.readthedocs.io/en/latest/arm/dhcp4-srv.html#iterative-allocator), a common Dynamic Host Configuration Protocol (DHCP) server, uses this order by default:

> It remembers the last offered address and offers this address, increased by one, to the next client.

[RFC 2131](https://www.rfc-editor.org/rfc/rfc2131.txt), section 2.2, gives a similar rule for the reuse of an address: "the server may choose the least recently assigned address."

An operator chooses the order on the pool:

```yaml
apiVersion: ipam.miloapis.com/v1alpha1
kind: IPPool
metadata:
  name: public-ipv4-example
spec:
  cidr: 192.0.2.0/24
  ipFamily: IPv4
  allocation:
    minPrefixLength: 32
    maxPrefixLength: 32
    strategy: NextFit
```

`FirstFit` stays the default. A pool that does not name `NextFit` allocates as it does today.

### 2. The position is a row per pool and address space

A new migration adds one table:

```sql
CREATE TABLE IF NOT EXISTS ipam_pool_next_address (
    pool_key     TEXT NOT NULL REFERENCES ipam_objects(key) ON DELETE CASCADE,
    scope_digest TEXT NOT NULL,
    next_address INET NOT NULL,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (pool_key, scope_digest)
);
```

The key is the key of `ipam_pool_search_floor`, for the reason that its comment gives ([`migrations/002_class_model.sql:965-971`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/migrations/002_class_model.sql#L965-L971)):

> A shared pool serves many spaces at once — that is the entire point of uniqueWithin — and they fill independently

`ON DELETE CASCADE` removes the positions of a deleted pool. A later pool with the same key starts with no position.

The position is a table of its own, not a column of the floor table, because the two rows follow opposite rules. The floor is a cache ([`migrations/002_class_model.sql:959-963`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/migrations/002_class_model.sql#L959-L963)):

> Deleting every row in this table changes no answer the service gives — only how long it takes to give it.

Every delete also lowers the floor. The position is state. A delete must not move it, and a lost position changes the order.

Any value of the position is safe. The search wraps, so a wrong position changes which free block a claim gets, never whether it gets one. For the floor, it is the opposite: a floor that is too high hides free space.

### 3. The search runs under the pool lock

```mermaid
flowchart TD
    A["A claim arrives for a NextFit pool"] --> B["Lock the pool row. Read the position."]
    B --> C{"Is a block free from the position to the end of the pool?"}
    C -- yes --> F["Give that block"]
    C -- no --> D{"Is a block free from the start of the pool?"}
    D -- yes --> F
    D -- no --> E["Refuse the claim: the pool is full"]
    F --> G["Write the address after the block as the new position. After the last block of the pool, write the start of the pool."]
    G --> H["Commit the position with the other writes of the claim"]
```

The pool lock, the floor and the position come in one round trip, the batch of [`lockPoolAndFloor`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocator/prefix.go#L128-L161). The position goes out with the other writes of the claim, in the batch of [`writeAllocation`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocator/prefix.go#L181-L191). So a `NextFit` claim adds no round trip to the ones that [milo-os/ipam#195](https://github.com/milo-os/ipam/issues/195) counts. Two cases add reads. A search that wraps reads the pages of its second search. A missing row costs one read of the highest claim, once for each pool and address space.

The first search uses the bounded scan, which takes a start address already ([`allocation.NewScan`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocation/scan.go#L70-L91)). So `internal/allocation/` needs no new search, and it stays standard-library only. The second search starts at the search floor, as a `FirstFit` search does.

Today [`findClaimBlock`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocator/prefix.go#L163-L180) and [`findBlock`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocator/prefix.go#L1046-L1053) send every strategy other than `FirstFit` to `FindFirstAvailableBlock`, which loads the whole address space. `NextFit` takes its own branch before that test, so it keeps the bounded scan.

The rules:

- The first search does not raise the floor, because it did not walk the addresses below the position. The second search raises the floor as `FirstFit` does.
- A claim that rolls back leaves the position as it was, because the write is in the transaction of the claim.
- A claim that names its address (`spec.address`) searches nothing, and it leaves the position as it was.
- With no row, the search starts just after the highest claim of the address space. With no claim, it starts at the start of the range. Reservations and carves do not count, because the order does not give them. A reservation at the end of the range would send the search back to the start. The rows keep no release history, so a block freed just before the change to `NextFit` can still come first, once.
- The read of the highest claim needs no new index. It reads [`idx_ipam_cidr_alloc_pool_addr`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/migrations/002_class_model.sql#L927-L929), the index of the bounded scan on `(pool_key, allocated_cidr)`, backwards, and stops at the first claim in the address space. The index carries `purpose` and `scope_digest`, so the filter on them reads the index's INCLUDE columns. A child pool made with `spec.parentPoolRef` holds a row of `purpose = 'Claim'` too, so the read also skips a row whose `allocation_key` names an `IPPool`. The index does not carry `allocation_key`, so each row of `purpose = 'Claim'` that the read reaches costs a read of its table row and a probe of `ipam_objects`. The read runs only for an address space with no position row, so no new index is needed. The read steps over the rows of other address spaces, and over the reservations and carves above the highest claim, as the bounded scan does.
- A carve takes a block out of the pool for a child pool, in every address space at once ([`carveFromPool`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocator/cascade.go#L629-L661)). Its search, `spaceAll`, has no floor row and no position row ([`lockPoolAndFloor`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocator/prefix.go#L138)). So `findBlock` treats `NextFit` as `FirstFit` for a carve: the search starts at the start of the range, and every position stays as it was. A child pool made with `spec.parentPoolRef` carves through `AllocatePrefix` instead, with `PrefixRequest.Carve` set. Its search treats `NextFit` as `FirstFit` too: it searches the default address space from its floor, as a carve from a `FirstFit` pool does, and it reads and writes no position. A carve that names its block leaves every position as it was too.
- A pool has one range today ([`parsePoolCIDR`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocator/prefix.go#L912-L922)). If a pool gets several, the order runs through them in the order of the scan. "The start" is then the start of the first range.
- A position can lie outside the range, for example after the `status.allocatedCIDR` of a child pool changes. The scan skips a range that lies below its start address, and it starts a range that lies above it at the range start ([`advanceParent`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocation/scan.go#L246-L272)). So the first search finds nothing, or it searches the whole range. The claim gets the lowest free block at or above the floor, and the new position lies inside the range.
- A retained allocation stays held, so the order skips it. When its lease ends, its block is freed where it lies and waits for the position like any other.

### 4. One block size only

Validation accepts `NextFit` only when `minPrefixLength` and `maxPrefixLength` are both set and equal. The check sits beside the check of today that the minimum is not above the maximum, in [`validateIPPool`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/registry/ipam/ippool/strategy.go#L207-L213). That function runs on create ([`Validate`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/registry/ipam/ippool/strategy.go#L109-L112)) and on update ([`ValidateUpdate`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/registry/ipam/ippool/strategy.go#L125-L148)). So the limits of a `NextFit` pool stay set and equal. A later write that makes them differ, or unsets one, is refused while the strategy is `NextFit`. To give out more than one size, an operator sets the strategy back to `FirstFit` in the same write or before it.

For the size, validation is all that `NextFit` adds. Since [milo-os/ipam#244](https://github.com/milo-os/ipam/pull/244), the allocator reads the two limits. [`checkPoolLimits`](https://github.com/milo-os/ipam/blob/d11f1b6bb598239b6a2cd2612d459b07db86e6ac/internal/allocator/limits.go#L21-L32) refuses a block outside them, for a claim ([`AllocatePrefix`](https://github.com/milo-os/ipam/blob/d11f1b6bb598239b6a2cd2612d459b07db86e6ac/internal/allocator/prefix.go#L72)) and for a carve ([`carveFromPool`](https://github.com/milo-os/ipam/blob/d11f1b6bb598239b6a2cd2612d459b07db86e6ac/internal/allocator/cascade.go#L640)). The refusal is a 400 `PrefixLengthRejected` that names the pool and the limit. On a pool with two equal limits, it refuses every block of another size. When several pools offer the class of a claim, IPAM passes over a pool whose limits refuse the claim for one that allows it ([`poolsAllowing`](https://github.com/milo-os/ipam/blob/d11f1b6bb598239b6a2cd2612d459b07db86e6ac/internal/allocator/discover.go#L120-L131)). So `NextFit` adds no refusal of its own, and a pool that child pools carve from at another size cannot use `NextFit`. The other strategies keep the behaviour of today.

A write that moves both limits to a new equal size passes validation. A claim or a child pool that holds a block keeps it, and a claim that takes back its retained block gets it ([milo-os/ipam#244](https://github.com/milo-os/ipam/pull/244)). So until the blocks of the old size are freed, the pool holds two sizes. Every new block is of the new size and takes one whole free slot, in either order, so `NextFit` adds no refusal; the old blocks keep some free addresses out of use until they go, in both orders.

A later change that relaxes this rule needs an alert for the refusal of [milo-os/ipam#197](https://github.com/milo-os/ipam/issues/197) first. A `NextFit` pool of mixed sizes refuses a large claim while it has free addresses, and no alert fires for that today.

## API Changes

Every place that names the strategies today gains `NextFit`:

- [`pkg/apis/ipam/v1alpha1/types.go`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/pkg/apis/ipam/v1alpha1/types.go#L47-L61): the constant, its comment and a value in the `+kubebuilder:validation:Enum` marker.
- [`pkg/apis/ipam/types.go`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/pkg/apis/ipam/types.go#L34-L38): the internal constant.
- [`internal/allocation/cidr.go`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/allocation/cidr.go#L19-L28): the `Strategy` constant of the allocation library.
- The `--strategy` flag of the command-line tool: its parser and error ([`cmd/milo-ipam/helpers.go`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/cmd/milo-ipam/helpers.go#L104-L106)) and its help ([`cmd/milo-ipam/pool.go`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/cmd/milo-ipam/pool.go#L178)).
- The documents: `docs/api.md`, `docs/guides/managing-ip-address-space.md`, `docs/guides/README.md` and `ARCHITECTURE.md`.
- Generated code: `task generate`, checked by `task verify:codegen`. The generated OpenAPI schema types `strategy` as a plain string with no list of values ([`zz_generated.openapi.go`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/pkg/generated/openapi/zz_generated.openapi.go#L122-L127)), so it should not change.

Also:

- `IPPool` validation refuses `NextFit` unless `minPrefixLength` and `maxPrefixLength` are both set and equal, on create and on update (section 4).
- No new error. A block of another size gets the refusal of [milo-os/ipam#244](https://github.com/milo-os/ipam/pull/244), a 400 `PrefixLengthRejected`.
- No change to `IPClaim`, `IPClass`, `IPAllocation` or any status.
- No new import. `internal/allocation/` stays standard-library only, by the fifth constraint of the repository's `CLAUDE.md`.

## Alternatives Considered

**A position computed from the claims that exist.** The search starts just after the newest claim that still exists, and no table is needed. Rejected: when the newest claim is deleted, the position falls back to its block, and the next claim gets the freed block at once. That is the failure that this proposal removes. In the pool `192.0.2.0/28`, A to D get `.0` to `.3`. D is deleted at once, and the next claim, E, gets `.3`.

**A position in the memory of each replica.** Kea keeps its position this way. Rejected: two replicas keep two positions, and each replica gives out blocks that the other one has passed. A restart loses the position, and the order goes back to the lowest free block. Kea's documentation names the same weakness:

> The iterative allocation underperforms when multiple DHCP servers share a lease database or are connected to a cluster.

**A position in `IPPool.status`.** Rejected for two reasons. The status holds one value for the pool, but a shared pool serves many address spaces. And an update of the status is unconditional and has no validation ([`ipPoolStatusStrategy`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/registry/ipam/ippool/strategy.go#L281-L298)), so a client that writes a stale copy moves the position back.

**A column of `ipam_pool_search_floor`.** Rejected: that table is a cache, and every delete lowers its row. The position must survive both (section 2).

**A random free block.** Rejected: in a small pool, a random choice often gives the freed block to one of the next few claims. A random choice also needs the whole free set, so it cannot use the bounded scan.

**The least recently released block first.** Rejected: it needs a row for each freed block until it is given again. RFC 2131's example is least recently *assigned*, which is the order `NextFit` gives. The two differ after the order wraps: a block freed just ahead of the position comes back next under `NextFit`, last under this rule.

**The last owner's block first.** Not proposed here. `NextFit` targets records that outlive their holder, not a tenant that sets out to take a freed address. For that, affinity is the follow-up: the last owner gets its address back first, as [RFC 2131, section 4.3.1](https://www.rfc-editor.org/rfc/rfc2131.html#section-4.3.1), gives a client its previous address first. [Pauley et al. (IEEE S&P 2022)](https://arxiv.org/abs/2204.05122) simulated this as IP tagging (Table VI). It cut the addresses that an attacker reached by 99.94%, while the oldest address first raised the median time to reuse by only 62% over a random choice.

**A hold with a deadline for every freed block.** Not proposed here. The retention lease of [milo-os/ipam#107](https://github.com/milo-os/ipam/issues/107) already holds a released address for its last holder until a deadline, class by class. A hold for every freed block keeps addresses out of use for the whole deadline. It could reuse the sweeper that ends retention leases ([`retention.go`](https://github.com/milo-os/ipam/blob/d11f1b6bb598239b6a2cd2612d459b07db86e6ac/internal/allocator/retention.go)), but every freed block would then stay a row until its deadline. The lease and `NextFit` work together: when a lease ends, its block waits for the position.

## Migration and Compatibility

- A new migration creates `ipam_pool_next_address`. It needs no backfill, because a missing row has a defined start (section 3).
- Existing pools do not change. `FirstFit` stays the default.
- An earlier version accepts `NextFit` in a pool write. Pool validation does not check the value of the strategy ([`validateIPPool`](https://github.com/milo-os/ipam/blob/b805f028c6b4f931de6dd25a8f6bcdb2c94d7220/internal/registry/ipam/ippool/strategy.go#L154-L231)), and the served schema lists no values. So no earlier replica refuses the value, and the order of the rollout is the operator's.
- On a `NextFit` pool, a replica of an earlier version sends the claim to `FindFirstAvailableBlock`. There `selectBlock` gives an unknown strategy its first candidate, the lowest free block. That replica loads the whole address space, as `BestFit` does. It refuses another block size by the limits of the pool, if it has [milo-os/ipam#244](https://github.com/milo-os/ipam/pull/244). It does not write the position, so the position stays behind, which is safe (section 2).
- Set a pool to `NextFit` only after every replica runs a version that knows it. Before a rollback to an earlier version, set each `NextFit` pool back to `FirstFit`. The table stays, and the earlier version does not read it.
- To undo the change for a pool, set its strategy back to `FirstFit`. Nothing then reads its rows in `ipam_pool_next_address`.

## Test Plan

**`internal/allocation` (pure unit).**

- A scan that starts at an address finds the first free block at or after it. It finds none when every block after it is held. A start below the range searches the whole range, and a start above it finds nothing.

**`internal/allocator` (postgres).**

- The reproduction of [milo-os/ipam#241](https://github.com/milo-os/ipam/issues/241), on a `NextFit` pool: the fourth claim gets `192.0.2.3/32`, not the freed `192.0.2.1/32`. This test fails on `main`. On a pool whose first address is reserved, the fourth claim gets `192.0.2.4/32`.
- The position wraps at the end of the pool and skips the held blocks.
- A herd of claims through many connections on one `NextFit` pool gets distinct blocks, each one after the one before.
- `TestADeleteLowersTheFloorAndLeavesThePosition`: on a `NextFit` pool, a delete leaves the position row as it was, and the same delete lowers the search floor to the freed block. Section 2 rests on the two rows following these opposite rules.
- A claim that rolls back leaves the position as it was.
- A claim that names its address leaves the position as it was.
- With no row, the first search starts just after the highest claim. A reservation or a carve above that claim does not move the start.
- A position outside the range gives the lowest free block, and the next position lies inside the range.
- A carve of the pool's size from a `NextFit` pool takes the lowest free block in every address space. Every position stays as it was. A carve of another size gets the refusal of `checkPoolLimits`.
- In an IPv6 `/64` pool, five claims that are made and deleted one after the other each get a new address.
- On a `NextFit` pool, a claim of another block size gets the 400 `PrefixLengthRejected` of `checkPoolLimits`, and the position stays as it was. `NextFit` adds no refusal of its own (section 4).
- `FirstFit` pools do not change: `TestReleasingBelowTheFloorMakesTheSpaceReachableAgain` still passes.

**`internal/registry/ipam` (validation).**

- `ippool`: `NextFit` is refused when `minPrefixLength` and `maxPrefixLength` differ, or when either one is not set, on create and on update. An update of a `NextFit` pool that makes the limits differ, or unsets one, is refused. An update that sets the strategy back to `FirstFit` and makes them differ in the same write passes.

**Chainsaw e2e (`test/e2e/`).**

- A new suite, `pool-next-fit`: a `/29` pool of single addresses, three claims, a delete of the second claim. The next claim gets the address after the third claim.

## Open Questions

1. **Is `NextFit` the right name?** Kea calls the same order "iterative". `NextFit` sits beside `FirstFit` and `BestFit`, which are the classic names of this family.
2. **Should `IPPool.status` show the position, read only?** An operator could then see where the order is. The table stays the source, and the status copy is for display only.
3. **Should validation also check the classes that a `NextFit` pool offers?** This document leans towards yes. A class that allows more than one size could then not use such a pool. Without the check, a claim of another size goes to another pool of its class that allows it, or it fails with the 400 of [milo-os/ipam#244](https://github.com/milo-os/ipam/pull/244) and counts in `ipam_allocation_failures_total` with `reason="invalid"`. So the mistake shows only as failed claims, when a claim arrives. The check needs the classes in the `spec.classNames` of the pool, which `validateIPPool` does not read today.
