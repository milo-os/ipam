# Managing IP address space with the CLI

This guide shows how to manage IP address space on Datum from the command line
using the `datumctl ipam` plugin — creating pools, claiming prefixes, inspecting
utilization, and releasing space.

> [!NOTE]
> The plugin is a thin, task-oriented front end over the `ipam.miloapis.com`
> API. Everything here maps to real resources; add `-o yaml` to any read command
> to see them. For the full field-level reference, see the
> [API reference](../api.md).

## The resource model

IPAM manages three kinds of objects:

| Kind | Scope | What it is |
|------|-------|------------|
| **IPPool** | cluster | An allocatable block of address space. A *root* pool declares a CIDR directly (`10.0.0.0/8`); a *child* pool carves a sub-prefix from a parent, letting you build a hierarchy. |
| **IPClaim** | project (namespace) | A request for a sub-block of a given size from a pool. Creating one allocates a CIDR **synchronously** — the allocated block comes back in the same call. |
| **IPAllocation** | project (namespace) | The system-created record of the CIDR an IPClaim was granted. You don't create these directly; a bound claim points at one. |

In the CLI these read as two nouns:

- `datumctl ipam pool …` — work with **IPPool**s
- `datumctl ipam prefix …` — claim and manage sub-blocks (**IPClaim** + its **IPAllocation**)

A pool and everything under it use a single address family — IPv4 **or** IPv6,
never mixed. Dual-stack means two pools.

## Before you begin

1. **Register the milo-os plugin catalog** (once per machine). The IPAM plugin
   is published in the milo-os catalog, not the built-in `datum` one, so
   datumctl needs to know about it before it can install or update `ipam` by
   name:

   ```sh
   datumctl plugin index add milo-os milo-os/cli-plugins
   ```

   `milo-os/cli-plugins` is GitHub shorthand for the catalog's index on that
   repo's main branch. datumctl treats third-party catalogs as untrusted and
   asks you to confirm — accept the prompt (or pass `--yes`). You can review
   what's registered with `datumctl plugin index list`.

2. **Install the plugin** (once per machine):

   ```sh
   datumctl plugin install ipam
   datumctl ipam version
   ```

   > [!TIP]
   > Prefer not to register a catalog? You can install straight from the GitHub
   > release instead — `datumctl plugin install milo-os/ipam` — but you won't get
   > catalog-managed discovery (`datumctl plugin search`) or `datumctl plugin
   > upgrade` by name.

3. **Make sure IPAM is enabled for your project.** IPAM is a provider-gated
   service. The first `datumctl ipam` command in a project runs an entitlement
   preflight; if the project isn't enabled yet, the CLI tells you and can submit
   a request:

   ```sh
   datumctl services enable ipam-miloapis-com
   ```

   Enabling requires provider approval, so there may be a wait before the
   commands below work.

4. **Know your scope.** Pools are cluster-scoped and shared; claims and
   allocations live in your active project. The plugin uses your current
   `datumctl` context; override per-invocation with `--org` / `--project`, and
   target a specific namespace with `-n`.

## Working with pools

### List pools and see utilization

```sh
datumctl ipam pool list
datumctl ipam pool list -o wide                 # adds child/prefix counts and phase
datumctl ipam pool list --selector environment=prod
```

The table shows each pool's CIDR, family, utilization, and largest free block —
the quickest read on remaining headroom.

### Inspect one pool

```sh
datumctl ipam pool show prod-backbone
```

Shows the CIDR, family, phase, parent (if any), visibility, utilization,
capacity, largest free prefix, and any allocation bounds.

### Create a root pool

A root pool owns a CIDR outright:

```sh
datumctl ipam pool create prod-backbone --cidr 10.0.0.0/8
```

The address family is inferred from the CIDR; pass `--family ipv4|ipv6` to be
explicit.

### Create a child pool (delegation)

A child pool carves a sub-prefix from a parent and can constrain the claim sizes
allowed beneath it:

```sh
datumctl ipam pool create us-west \
  --parent prod-backbone \
  --prefix-length 16 \
  --min-length 24 --max-length 28 \
  --strategy BestFit
```

`--prefix-length` is the size that the child pool takes from the parent.
`--min-length` and `--max-length` bound the prefixes that claims and child pools
may take from this pool. `--strategy` picks how IPAM chooses a free block:
`FirstFit`, `BestFit`, `LeastUtilized` or `NextFit`.

`NextFit` gives out the block after the last block that the pool gave, so a
freed address goes back into use last. Records outside IPAM that still name the
address then do not send its traffic to the next holder at once. A `NextFit`
pool gives out one block size. IPAM refuses the pool unless both limits name
that size, and refuses a claim of another size. A pool of single IPv4
addresses:

```sh
datumctl ipam pool create public-v4 \
  --cidr 192.0.2.0/24 \
  --min-length 32 --max-length 32 \
  --strategy NextFit
```

The rule holds on every later update. To give out more than one size, set the
strategy back to `FirstFit` in the same update that changes the limits.

Set a pool to `NextFit` only after every IPAM replica runs a version that knows
it. A replica of an earlier version gives a `NextFit` pool's claims the lowest
free block. Before a rollback to an earlier version, set each `NextFit` pool
back to `FirstFit`. Leave the table `ipam_pool_next_address` in place, so that
the rollback needs no data step. Do not run the Down section of migration
`010_pool_next_address.sql`: it drops the table.

A pool keeps its row in `ipam_pool_next_address`, the address that its next
search starts from, after you set the pool back to `FirstFit`. If you set the
pool to `NextFit` again later, its first claim starts at that old address. So
that claim can get an address that was freed recently.

Use `--visibility platform|consumer|shared` to control who can allocate from the
pool, and `--dry-run` to preview without creating anything.

### Release a pool

Releasing a pool is the highest blast-radius action, so it asks you to confirm
by typing the pool name, and refuses if the pool still has child pools or active
prefixes:

```sh
datumctl ipam pool release us-west --dry-run    # show the blast radius first
datumctl ipam pool release us-west              # prompts for confirmation
datumctl ipam pool release us-west --cascade    # also release everything beneath it
```

## Claiming prefixes

Claiming allocates a sub-block and returns the CIDR **in the same command** —
no polling.

### Claim by size

```sh
datumctl ipam prefix claim --pool prod-backbone --length 24
```

You get back the allocated CIDR, the prefix (IPClaim) name, the bound
allocation, and the pool's before→after utilization.

Select the pool by label instead of by name with `--selector`/`-l`. Request a
specific family with `--family` when it can't be inferred from the pool.

### Make retries safe (idempotency)

Claims are **not** idempotent by default — each one consumes space. Pass a
stable `--name` so a retried claim returns the *existing* allocation instead of
consuming a second block:

```sh
datumctl ipam prefix claim --pool prod-backbone --length 24 --name app-net-3
```

This is the recommended form for scripts and CI.

### Preview without consuming space

`--dry-run` runs a server-side dry run: the server computes the exact block it
*would* allocate and rolls back, so the preview is accurate and nothing is
consumed:

```sh
datumctl ipam prefix claim --pool prod-backbone --length 14 --dry-run
```

### Other claim options

- `--cidr 10.1.0.0/24` — convenience that sets `--length` and `--family` from a
  CIDR (the server allocates by length; it does not pin an exact block).
- `--reclaim-policy Delete|Retain` — whether the underlying allocation is freed
  when the claim is deleted (`Delete` is the default). `Retain` on a class that
  deletes by default is refused unless the class sets `retentionLease` or the
  pool sets `maxRetentionLease`, so an address is never held for good on a
  claim's say-so; a class that retains by default needs neither. A retained
  allocation shows when its class's or pool's retention lease runs out
  (`datumctl ipam allocation show`); after it, the address is eligible for
  release, and the retention sweeper releases it back to the pool shortly
  afterwards when it runs in enforce mode, the default. Release it sooner with
  `datumctl ipam allocation release`. A consumer can release one that has a
  lease deadline; one with no deadline (lease `none`, as under a class that
  retains by default with no lease) can be released only by an IPAM Admin, or
  by deleting its namespace.

### List, inspect, and release prefixes

```sh
datumctl ipam prefix list                       # your claimed prefixes
datumctl ipam prefix list --pool prod-backbone -o wide

datumctl ipam prefix show app-net-3             # by claim name…
datumctl ipam prefix show 10.24.0.0/24          # …or by allocated CIDR

datumctl ipam prefix release app-net-3 --dry-run
datumctl ipam prefix release app-net-3          # prompts for confirmation
```

## Output formats and scripting

Every read command supports the same output contract — data on stdout,
diagnostics on stderr:

- `-o table` (default) / `-o wide` — human tables
- `-o json` / `-o yaml` — the real resources, a stable contract for scripts
- `-o name` — just `kind/name`, for piping
- `--quiet` on `prefix claim` prints **only the allocated CIDR** — the one fact a
  script usually wants:

  ```sh
  CIDR=$(datumctl ipam prefix claim --pool prod-backbone --length 24 \
           --name app-net-3 --quiet)
  ```

Exit codes are stable and distinct per failure class, so scripts can branch on
them:

| Code | Name | Meaning |
|------|------|---------|
| 0 | — | Success |
| 1 | `IPAM_ERROR` | Generic / unexpected error |
| 2 | `IPAM_USAGE` | Invalid flags or arguments |
| 3 | `IPAM_FORBIDDEN` | Permission denied (RBAC) |
| 4 | `IPAM_NOT_FOUND` | No such pool/prefix (or not visible in this project) |
| 5 | `IPAM_CONFLICT` | Name or block already exists |
| 6 | `IPAM_INVALID` | Validation error (bad CIDR, length out of bounds) |
| 7 | `IPAM_POOL_EXHAUSTED` | The pool has no block of the requested size |
| 8 | `IPAM_UNAVAILABLE` | Transport / connection failure |
| 9 | `IPAM_ABORTED` | You declined a confirmation prompt |

## Troubleshooting

- **`IPAM_UNAVAILABLE` mentioning service entitlement** — IPAM isn't enabled for
  the project yet. Run `datumctl services enable ipam-miloapis-com` and wait for
  approval.
- **`IPAM_NOT_FOUND` on a pool you expect to see** — pools are visibility-scoped;
  it may not be visible in your active project. Run `datumctl ipam pool list` to
  see what you can allocate from.
- **`IPAM_POOL_EXHAUSTED` (exit 7)** — the pool has no free block of the
  requested size. `datumctl ipam pool show <pool>` reports the largest free
  prefix; request a smaller block or free space.
- **A claim consumed space you didn't expect** — claims aren't idempotent unless
  you pass `--name`. Re-running without a stable name allocates again.

## See also

- [IPAM API reference](../api.md) — kinds, fields, and error codes
- [IPAM integration guide](../integration-guide.md) — using the API directly
- `datumctl ipam <command> --help` — full, current flag reference for any command
