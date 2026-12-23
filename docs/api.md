# IPAM API Reference (`ipam.miloapis.com/v1alpha1`)

The IPAM service exposes three resources in the `ipam.miloapis.com` API group.
Claim CREATEs are synchronous — the allocated CIDR is returned in the response
body, no polling required.

New to IPAM? Start with the [CLI guide](guides/managing-ip-address-space.md);
this page is the field-level reference.

## Resources

| Kind | Scope | Purpose |
|------|-------|---------|
| `IPPool` | Cluster | An allocatable block of address space. A *root* pool declares a CIDR; a *child* pool carves a sub-prefix from a parent pool. |
| `IPClaim` | Namespace | A request for a sub-prefix of a given size from a pool. Bound synchronously on CREATE. |
| `IPAllocation` | Namespace | System-created record of the CIDR carved out of a pool by an IPClaim. Not created directly. |

A pool and everything allocated from it share a single address family; IPv4 and
IPv6 are never mixed.

## Shared enums

```go
IPFamily        = IPv4 | IPv6
AddressScope    = Public | Private
Strategy        = FirstFit | BestFit | LeastUtilized | NextFit
ReclaimPolicy   = Delete | Retain
ClaimPhase      = Pending | Bound | Releasing | Error
PoolPhase       = Pending | Ready | Exhausted | Error
AllocationPhase = Pending | Ready | Exhausted | Error
```

## Allocation flow

An IPClaim CREATE runs synchronously inside one PostgreSQL transaction:

1. `SELECT ... FOR UPDATE` on the parent pool row (O(1) lock)
2. Load existing allocations for the pool
3. `FindFirstAvailableBlock` (Go) — returns HTTP 507 if the pool is full
4. `INSERT` the allocation row (and, when configured, a child IPPool in the same transaction)
5. `UPDATE` the claim with `status.allocatedCIDR` and `status.phase = Bound`
6. `INSERT` changelog rows for watchers
7. `COMMIT`

The claim's CREATE response body contains the allocated CIDR.

## IPPool

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `spec.cidr` | CIDR string | root pools | The block a root pool owns (e.g. `10.0.0.0/8`). |
| `spec.ipFamily` | IPFamily | no | Inferred from `cidr` when omitted. |
| `spec.parentPoolRef.name` | string | child pools | Parent pool to carve from (same namespace/cluster scope). |
| `spec.prefixLength` | int (0–128) | child pools | Size to carve from the parent. |
| `spec.allocation.minPrefixLength` | int | no | Shortest prefix length, so the largest block, that a claim or a child pool may take from this pool. Unset is no limit. See [Prefix limits](#prefix-limits). |
| `spec.allocation.maxPrefixLength` | int | no | Longest prefix length, so the smallest block, that a claim or a child pool may take from this pool. Unset is no limit. See [Prefix limits](#prefix-limits). |
| `spec.allocation.strategy` | Strategy | no | How IPAM chooses a free block. `FirstFit` is the default. See [Allocation strategies](#allocation-strategies). |
| `spec.visibility` | `platform` \| `consumer` \| `shared` | no | Who may allocate from the pool. |
| `spec.maxRetentionLease` | duration | no | Caps how long any allocation of this pool may stay retained, whatever its class asks for; see [Retention leases](#retention-leases). Positive, at most `8760h`. Lowering it brings forward the deadlines of allocations the pool already retains; raising or removing it moves none back. A cap also lets a claim override a Delete class that sets no lease to `Retain`. |
| `status.phase` | PoolPhase | — | Lifecycle phase. |
| `status.allocatedCIDR` | CIDR string | — | Effective CIDR (declared for root pools, carved for child pools). |
| `status.ipFamily` | IPFamily | — | Effective family. |
| `status.capacity` | `{total, allocated, available}` | — | Address counts; exact for IPv4, saturated for very large IPv6 spaces. |
| `status.largestFreePrefix` | int (0–128) | — | Prefix length of the largest free aligned block; `0` when exhausted. |
| `status.utilizationPercent` | int (0–100) | — | Allocated share, accurate for IPv4 and IPv6. |

`IPPool` is cluster-scoped (`shortName: ippool`).

### Prefix limits

`minPrefixLength` and `maxPrefixLength` are checked when a block is allocated.
A block that is already held stays.

- A claim outside a pool's limits draws on another pool that offers its class
  and allows it. With none, it is refused with 400 `PrefixLengthRejected`, and
  the message names the pool and the limit.
- A child pool outside its parent's limits gets the same 400. A child pool
  stored without a range shows the refusal on its `Allocated` condition, with
  the reason `PrefixLengthRejected`.
- For a class with a parent, the pool that offers the root class gives the
  chain blocks of the root class's `defaultPrefixLength`. Its limits bound that
  length, not the claim's. A chain that has its pools for the claim's scope
  takes nothing from it.

### Allocation strategies

`spec.allocation.strategy` chooses which free block of the pool a claim gets.

| Strategy | The block a claim gets |
|----------|------------------------|
| `FirstFit` | The lowest free block. The default. |
| `BestFit` | The free block in the smallest free region that fits. |
| `LeastUtilized` | A free block in the least used parent range. |
| `NextFit` | The block after the last block that the pool gave. |

With `FirstFit`, `BestFit` and `LeastUtilized`, a freed block usually goes to
the next claim. DNS records, allow lists and clients that still name a freed
address then send its traffic to the new holder.

`NextFit` gives a freed block out last. At the end of the range, the order
starts again at the start and skips the held blocks. A freed block comes back
only when the order reaches it again. `NextFit` promises an order, not a time:
a full pool gives the freed block to the next claim.

- A `NextFit` pool gives out one block size. IPAM refuses a create or an
  update of a `NextFit` pool with 422 `Invalid`, unless the pool sets
  `minPrefixLength` and `maxPrefixLength` to the same value. A claim or a child pool of another
  size gets the 400 `PrefixLengthRejected` of [Prefix limits](#prefix-limits).
  To give out more than one size, set the strategy back to `FirstFit` in the
  same write that changes the limits.
- IPAM keeps a position for each address space of the pool. A delete does not
  move it, and a claim that names its address does not move it.
- A child pool made with `spec.parentPoolRef` takes its block in the order, as
  a claim does. A carve for a pool that a class provisions takes the lowest
  block free in every address space, as with `FirstFit`. It does not move the
  position.

## IPClaim

| Field | Type | Required | Notes |
|-------|------|----------|-------|
| `spec.ipFamily` | IPFamily | yes | Address family to allocate. |
| `spec.addressScope` | AddressScope | no | Copied from the claim's class on create; if set, must agree with the class. Immutable. |
| `spec.prefixLength` | int (0–128) | yes | Requested sub-prefix size; must be valid for the family and within the pool's min/max. |
| `spec.poolRef` | NamespacedRef | one of | Pin to a specific pool (optionally in another project via `projectRef`). |
| `spec.poolSelector` | PoolSelector | one of | Pick a pool by labels (optionally scoped by `projectRef`). |
| `spec.reclaimPolicy` | ReclaimPolicy | no | `Delete` (default) or `Retain` the allocation when the claim is deleted. A claim recreated under the same name, namespace and project takes a retained address back if it resolves to the same class (defining project and name), family and address scope, the same uniqueWithin address space, a pool it would be placed in now, and the same size and address; otherwise 409 `RetainedAllocationMismatch` naming the field. Scope refs match by apiGroup/kind/name, so a network recreated under the same name reclaims. A reclaim is a create and counts against claim quota (milo-os/milo#1028). `Retain` on a claim whose class defaults to `Delete` needs a finite lease, from the class's `retentionLease` or the `maxRetentionLease` of the pool the claim lands in (for a reclaim, the pool holding the address); otherwise 422 `RetentionLeaseRequired`. A class whose own default is `Retain` needs no lease. Checked at create only; see [Retention leases](#retention-leases) for the edits that can still leave an address retained with no lease. Immutable. |
| `spec.ownerRef` | ObjectRef | no | Opaque `{apiGroup, kind, namespace, name}` consumer reference. |
| `status.phase` | ClaimPhase | — | `Bound` after synchronous allocation. |
| `status.allocatedCIDR` | CIDR string | — | Set on `Bound`. |
| `status.boundAllocationRef.name` | string | — | The IPAllocation this claim is bound to. |

`IPClaim` is namespace-scoped (`shortName: ipclaim`). Allocation is **not**
idempotent unless the claim has a stable `metadata.name`: re-creating a claim
with the same name returns the existing allocation rather than consuming another
block.

## IPAllocation

| Field | Type | Notes |
|-------|------|-------|
| `spec.ipFamily` | IPFamily | Family of the allocated block. |
| `spec.poolRef.name` | string | Pool the block was carved from. |
| `spec.claimRef.name` | string | The claim holding the allocation; unset once its claim is deleted under `Retain`. |
| `status.phase` | AllocationPhase | Lifecycle phase. |
| `status.allocatedCIDR` | CIDR string | The allocated block. |
| `status.retainedAt` | timestamp | When the claim was deleted under `Retain`. Unset while a claim holds the allocation. |
| `status.expiresAt` | timestamp | When the retention lease runs out: retention plus the effective lease, rounded up to the whole second so it is never before the full lease. The address is released on a retention sweeper pass shortly after it, usually the next; see below. Unset when no lease applies, and while a claim holds the allocation. |
| `status.conditions[type=Retained]` | Condition | `True` while retained, with reason `LeaseActive` (a deadline is set), `NoLease`, or `LeasePending` (the lease could not be evaluated at the delete; the sweeper evaluates it). `False`/`Reclaimed` once a recreated claim takes it back. |

`IPAllocation` is namespace-scoped (`shortName: ipalloc`) and system-created; it
records the block granted to an IPClaim. Its status is written only by the
server: `ipallocations/status` serves get and nothing else. Deleting an
IPAllocation releases its address, and it is refused with 409 while a claim is bound to the allocation.

Its table output has an `Expires` column: the time left on the lease, `never` with no lease, `<pending>` while unevaluated, and `<none>` while a claim holds it.

Who may release a retained allocation depends on its deadline:

| Retained allocation | Who can release it |
|---|---|
| Has a lease deadline (`status.expiresAt` set, running or passed) | IPAM Consumer (`ipallocations.delete`) or IPAM Admin |
| No lease deadline (`expiresAt` unset: reason `NoLease`, or `LeasePending` while unevaluated) | IPAM Admin only (`ipallocations.release-unleased`, on top of delete), or deleting its namespace |

An address held with no deadline is held on purpose, typically because whatever owned it, such as a VPC or a subnet whose class retains by default with no lease, still uses it; freeing it would let the next claim take an address in use. The server checks `release-unleased` itself, against the row it is about to delete and under the locks it deletes it under, and refuses a caller without it with 403. A server with no authorizer configured refuses every such release.

Deleting a namespace still frees every address its allocations hold, with or without a deadline. The server also admits the release for a caller allowed `deletecollection` on `ipallocations` in the namespace, which the namespace controller holds through Kubernetes RBAC on every resource. No Milo IAM role can grant it: the ipallocations ProtectedResource does not declare it.

The same permission is needed to take an address with no deadline back under `reclaimPolicy: Delete`. Recreating the claim under its own name with a `Delete` policy, its own or its class's, would free the address when that claim is deleted, so without the permission the create is refused with 403 and the allocation stays retained. A claim that does not match the retained allocation (its class, family, scope, prefix length or address) gets the 409 `RetainedAllocationMismatch` first, since the permission would not let it take the address back. A reclaim under `Retain`, or of an address with a lease deadline, needs nothing more than creating the claim. A dry run is answered the same way.

## Retention leases

An `IPClass` may set `spec.retentionLease` and an `IPPool`
`spec.maxRetentionLease`. When a claim is deleted under `Retain`, the effective
lease is the shorter of the two, and either alone applies if the other is
unset. It is fixed at that moment and shown as `status.expiresAt` on the
IPAllocation. Changing the class later does not move a deadline already set;
lowering the pool's cap does, straight after the update and, should that
attempt fail, on the retention sweeper's next pass. With neither set there is
no deadline.

A claim may retain what its class would delete only under a lease. A claim
setting `reclaimPolicy: Retain` against a class whose own default is `Delete`
is refused with 422 `RetentionLeaseRequired` when neither the class's
`retentionLease` nor the `maxRetentionLease` of the pool the claim lands in is
set, because its address would be held with no end. The check is made under
the pool's lock, against the pool the claim is actually placed in, and a
reclaim is held to it against the pool holding the retained address; a refused
reclaim leaves the address retained, and recreating the claim without the
override takes it back. A claim under a chained class whose pool for its scope
does not exist yet is refused before anything is provisioned: provisioned
pools carry no cap, so under a chained class it is the class's
`retentionLease` that admits the override. A dry run is refused the same way.
A class whose own default is `Retain` is the operator's decision and is not
checked: its allocations may be retained without a lease.

The rule is checked when the claim is created, and only then. The lease itself
is resolved from the class and pool as they stand when the claim is deleted, so
these edits made while the claim is bound can still leave its address retained
with no lease:

- the class's `retentionLease`, or the pool's `maxRetentionLease`, is removed;
- the class is deleted, and a class that no longer exists sets no lease;
- the claim stated `Retain` under a class whose default was `Retain`, and the
  class's default is then changed to `Delete`.

**An expired retained address is released.** The apiserver's retention
sweeper runs every minute by default. On a pass shortly after an allocation's
`expiresAt`, usually the next, it deletes the IPAllocation and returns the
address to the pool, where the next claim can be given it. A release can wait
for a later pass: a pass skips a pool a live claim holds at that moment, a
release that fails leaves the allocation held until a pass succeeds, and each
pass releases at most a fixed budget of rows, oldest deadline first, so a
backlog is worked through over several passes. A recreated claim that reclaims
the address before it is released keeps it.
An allocation with no lease is never released by the sweeper. Releases are
counted in `ipam_retention_releases_total{mode="enforce"}`.

An operator can run the sweeper with `--retention-sweep-mode=observe`
(`RETENTION_SWEEP_MODE=observe`). It still evaluates leases and publishes
`ipam_retained_allocations`, and counts each deadline as it passes in
`ipam_retention_releases_total{mode="observe"}`, but it releases nothing: an
expired retained address stays held until its IPAllocation is deleted or a
recreated claim reclaims it.

## Errors

| HTTP | Reason |
|------|--------|
| 400 | Validation error (invalid CIDR, length out of bounds) |
| 403 | RBAC denial, or releasing a retained IPAllocation that has no lease deadline, or reclaiming one under `reclaimPolicy: Delete`, without `ipallocations.release-unleased` |
| 404 | No such pool/prefix, or not visible in the caller's project |
| 409 | Conflict (name or block already exists) |
| 422 | Invalid (an immutable field changed; `RetentionLeaseRequired`: a `Retain` override with no lease to bound it) |
| 507 | Pool exhausted (Insufficient Storage) |

The `datumctl ipam` CLI maps these to stable exit codes — see the
[CLI guide](guides/managing-ip-address-space.md#output-formats-and-scripting).
