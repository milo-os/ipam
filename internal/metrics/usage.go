package metrics

import (
	"k8s.io/component-base/metrics"
)

// Usage emission series (internal/usage). None carries a project: usage per
// project is billing's to report, and the label would grow with every tenant.

// UsageEvents counts usage events handed to the billing collector, by result:
// recorded, or error when the collector did not take one. An error stops the
// window, which is emitted again in full on the next pass.
var UsageEvents = metrics.NewCounterVec(
	&metrics.CounterOpts{
		Namespace:      "ipam",
		Name:           "usage_events_total",
		Help:           "Usage events handed to the billing collector, by result",
		StabilityLevel: metrics.ALPHA,
	},
	[]string{"result"},
)

// UsagePassErrors counts emission passes that failed. The next pass retries
// from the same window, so a steady rate means usage is not reaching billing.
var UsagePassErrors = metrics.NewCounter(
	&metrics.CounterOpts{
		Namespace:      "ipam",
		Name:           "usage_pass_errors_total",
		Help:           "Usage emission passes that failed",
		StabilityLevel: metrics.ALPHA,
	},
)

// UsageWindowsSkipped counts closed windows the emitter gave up on because it
// was further behind than it catches up. Usage in them is never billed.
var UsageWindowsSkipped = metrics.NewCounter(
	&metrics.CounterOpts{
		Namespace:      "ipam",
		Name:           "usage_windows_skipped_total",
		Help:           "Closed usage windows not emitted because the emitter was too far behind",
		StabilityLevel: metrics.ALPHA,
	},
)

// UsageEmittedThrough is the end of the last window this process emitted, as
// Unix seconds. It is zero until the emitter's first pass that emits, and in
// the apiserver, which never emits. Alert on the newest value falling behind
// the clock.
var UsageEmittedThrough = metrics.NewGauge(
	&metrics.GaugeOpts{
		Namespace:      "ipam",
		Name:           "usage_emitted_through_timestamp_seconds",
		Help:           "End of the last usage window emitted by this process, as Unix seconds",
		StabilityLevel: metrics.ALPHA,
	},
)
