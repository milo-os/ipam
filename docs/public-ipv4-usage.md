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

A separate process emits usage: `ipam usage-emitter` (`internal/usage`), run
as the `ipam-usage-emitter` Deployment. It reads the IPAM database and sends
events to the billing collector. The apiserver takes no part: its pods have
no route to the collector and run no billing code.

Time is cut into 5-minute windows on the clock. After a
window closes, the emitter reads the addresses held and sends one event per
allocation with the seconds it was held in that window.

- **One emitter.** The Deployment runs one replica. If two ever run, a
  Postgres advisory lock gives each pass to one of them.
- **No double billing.** `ipam_usage_watermarks` records the last window
  emitted. A window that fails part-way is sent again in full, and each event
  has the same id as before, so billing drops the repeats.
- **Catching up.** After downtime the emitter sends the windows it missed, up
  to 24 hours, for the addresses still held.
- **Activation.** The first pass an environment runs records that instant in
  `ipam_usage_watermarks.active_from` and emits nothing. No event counts time
  before it. Switching emission on at 12:02 bills from 12:02, not from 12:00
  or 11:55.

## What is not billed

The emitter reads the addresses held when a pass runs. It keeps no history of
released addresses, so an address released before the pass that would have
reported it is missing from that pass, and its unreported time is never
billed. This is always in the customer's favour.

| Situation | What is lost |
|---|---|
| Normal running | The window an address is released in, plus the seconds until the next pass: under 10 minutes of one address per release. |
| The emitter is down, or can't reach the collector | For each address released during the outage, every window since the last one emitted. An address released 11 hours into a 12-hour outage loses all 11 hours. Addresses still held when it recovers lose nothing. |
| Down for more than 24 hours | As above, and windows more than 24 hours old are skipped for every address. |

The loss is bounded by the length of the outage: one address released during
a 12-hour outage loses at most 12 address-hours. The apiserver keeps serving
while the emitter is down, so addresses can be released during the outage.
The outage itself shows as
`ipam_usage_emitted_through_timestamp_seconds` falling behind the clock.

Billing this time exactly needs a record of each release, written in the
transaction that releases the address. That is not built.

## Turning it on

1. Run migration 009 (`ipam_usage_watermarks`).
2. Use the `service-catalog-public-ipv4` component, which declares the meter.
3. Add the `usage-emission` component. It runs the `ipam-usage-emitter`
   Deployment with `USAGE_ENDPOINT` set to the billing collector, the label
   `billing.miloapis.com/emits-usage: "true"` the collector admits, and a
   NetworkPolicy allowing egress to it.
4. Give the emitter the database. It reads `POSTGRES_DSN` from the
   `postgres-credentials` Secret. An environment that patches the apiserver's
   DSN patches the emitter's the same way, and lets pods labelled
   `app: ipam-usage-emitter` reach its database or pooler. The pooler must be
   in session mode: the advisory lock belongs to a session.

Usage is recorded as soon as emission is on. A project is charged only once
billing has a `ServicePricing` on the meter and that pricing is on the
project's Offer. Prices are per IP-hour, so the pricing converts with
`unitConversion.meterUnitsPerPricingUnit: "3600"`.

## Watching it

| Metric | Meaning |
|---|---|
| `ipam_usage_events_total{result}` | Events the collector took (`recorded`) or refused (`error`) |
| `ipam_usage_pass_errors_total` | Passes that failed; the next one retries the same window |
| `ipam_usage_emitted_through_timestamp_seconds` | End of the last window the emitter sent |
| `ipam_usage_windows_skipped_total` | Windows given up on after more than 24 hours behind |

The emitter serves these on `:8080/metrics`; the `observability` component's
`PodMonitor` scrapes them. The apiserver exports the same series, always
zero.

If `ipam_usage_emitted_through_timestamp_seconds` from the emitter is more
than a few windows old, usage isn't reaching billing: check the emitter's
logs for `Usage emission pass failed`, and that it can reach the database
and the collector.
