# Public IPv4 usage for billing

Public IPv4 addresses are billed by the time a project holds them. IPAM
measures that time and sends it to billing; billing prices it.

## What is measured

The meter is `ipam.miloapis.com/public-ipv4/address-seconds`: one for each
second a project holds one public IPv4 address through a bound `IPClaim`.

- An address counts from when its claim holds it until the claim is deleted.
- A claim holding a prefix counts every address in it. A `/30` held for an
  hour is 4 × 3600.
- An address retained with no claim is not counted. Quota doesn't count it
  either, and its lease limits how long it can be kept.
- Private addresses, IPv6, pool carves and reservations are never counted.

The quota metric `ipam.miloapis.com/public-ipv4claims` counts the same claims,
but it is a gauge and bills as its latest value, so it can't say how long an
address was held. It stays the limit on how many a project may hold.

## How it is emitted

The apiserver emits usage when `--usage-endpoint` is set
(`internal/usage`). Time is cut into 5-minute windows on the clock. After a
window closes, the emitter reads the addresses held and sends one event per
allocation with the seconds it was held in that window.

- **One replica per pass.** Every replica runs the loop; a Postgres advisory
  lock gives each pass to one.
- **No double billing.** `ipam_usage_watermarks` records the last window
  emitted. A window that fails part-way is sent again in full, and each event
  has the same id as before, so billing drops the repeats.
- **The window an address is released in isn't billed.** The emitter reads
  what is held after the window closes. That under-bills a release by up to
  a window, in the customer's favour.
- **Catching up.** After downtime the emitter sends the windows it missed, up
  to 24 hours. Older windows are skipped and never billed.
- **First run.** With no watermark, emission starts at the window that has
  just closed. Nothing held earlier is billed.

## Turning it on

1. Run migration 009 (`ipam_usage_watermarks`).
2. Use the `service-catalog-public-ipv4` component, which declares the meter.
3. Add the `usage-emission` component. It sets `USAGE_ENDPOINT` to the billing
   collector, labels the pods `billing.miloapis.com/emits-usage: "true"` so
   the collector accepts them, and allows egress to it.

Usage is recorded as soon as emission is on. A project is charged only once
billing has a `ServicePricing` on the meter and that pricing is on the
project's Offer. Prices are per IP-hour, so the pricing converts with
`unitConversion.meterUnitsPerPricingUnit: "3600"`.

## Watching it

| Metric | Meaning |
|---|---|
| `ipam_usage_events_total{result}` | Events the collector took (`recorded`) or refused (`error`) |
| `ipam_usage_pass_errors_total` | Passes that failed; the next one retries the same window |
| `ipam_usage_emitted_through_timestamp_seconds` | End of the last window this replica emitted |
| `ipam_usage_windows_skipped_total` | Windows given up on after more than 24 hours behind |

If the newest `ipam_usage_emitted_through_timestamp_seconds` across replicas
is more than a few windows old, usage isn't reaching billing: check the
apiserver logs for `Usage emission pass failed` and that the collector is
reachable.
