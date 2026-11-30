package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/logs"
	logsapi "k8s.io/component-base/logs/api/v1"
	"k8s.io/component-base/metrics/legacyregistry"
	"k8s.io/klog/v2"

	"go.miloapis.com/billing/emission"

	"go.miloapis.com/ipam/internal/usage"
)

// usageEmitterMaxConns is the emitter's whole pool: one connection holds the
// advisory lock and runs the pass, one reads the clock, one answers /readyz.
const usageEmitterMaxConns = 3

// UsageEmitterOptions configures `ipam usage-emitter`.
type UsageEmitterOptions struct {
	// PostgresDSN is the IPAM database. Falls back to $POSTGRES_DSN.
	PostgresDSN string
	// UsageEndpoint is the billing collector's CloudEvents URL.
	UsageEndpoint string
	// MetricsBindAddress serves /metrics, /healthz and /readyz over plain
	// HTTP. Empty serves none of them.
	MetricsBindAddress string
	// Logs is the logging configuration, the same flags `ipam serve` takes.
	Logs *logsapi.LoggingConfiguration
}

// AddFlags registers the emitter's flags.
func (o *UsageEmitterOptions) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.PostgresDSN, "postgres-dsn", o.PostgresDSN,
		"PostgreSQL connection string for the IPAM database. Defaults to $POSTGRES_DSN.")
	fs.StringVar(&o.UsageEndpoint, "usage-endpoint", o.UsageEndpoint,
		"URL of the billing collector's CloudEvents endpoint, for example "+
			"http://billing-usage-collector-vector.billing-system.svc.cluster.local:9880/cloudevents. Required.")
	fs.StringVar(&o.MetricsBindAddress, "metrics-bind-address", o.MetricsBindAddress,
		"Address /metrics, /healthz and /readyz are served on, over plain HTTP. Empty serves none of them.")
}

// Complete fills what the flags left unset from the environment.
func (o *UsageEmitterOptions) Complete() {
	if o.PostgresDSN == "" {
		o.PostgresDSN = os.Getenv("POSTGRES_DSN")
	}
}

// Validate reports what is missing.
func (o *UsageEmitterOptions) Validate() error {
	if o.PostgresDSN == "" {
		return fmt.Errorf("--postgres-dsn or POSTGRES_DSN is required")
	}
	if o.UsageEndpoint == "" {
		return fmt.Errorf("--usage-endpoint is required")
	}
	return nil
}

// NewUsageEmitterCommand runs the usage emitter: the process that sends the
// usage public IPv4 addresses are billed on to the billing collector.
//
// It is its own process, not part of `ipam serve`, so the pods that serve the
// API need neither the collector's admission label nor a way out to it, and
// billing code never runs in the apiserver.
func NewUsageEmitterCommand() *cobra.Command {
	o := &UsageEmitterOptions{MetricsBindAddress: ":8080", Logs: logsapi.NewLoggingConfiguration()}

	cmd := &cobra.Command{
		Use:   "usage-emitter",
		Short: "Emit the usage IPAM is billed on to the billing collector",
		Long: `Emits public IPv4 usage to the billing collector, in fixed windows.

It reads the addresses held from the IPAM database and needs nothing from the
apiserver. Run one replica. A second one is safe: a Postgres advisory lock
gives each pass to one of them and a window is emitted once.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			o.Complete()
			if err := o.Validate(); err != nil {
				return err
			}
			if err := logsapi.ValidateAndApply(o.Logs, utilfeature.DefaultMutableFeatureGate); err != nil {
				return fmt.Errorf("apply logging configuration: %w", err)
			}
			defer logs.FlushLogs()
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			return runUsageEmitter(ctx, o)
		},
	}
	o.AddFlags(cmd.Flags())
	logsapi.AddFlags(o.Logs, cmd.Flags())
	return cmd
}

// runUsageEmitter emits until ctx is done.
func runUsageEmitter(ctx context.Context, o *UsageEmitterOptions) error {
	recorder, err := emission.NewUsageRecorder(emission.WithEndpoint(o.UsageEndpoint))
	if err != nil {
		return fmt.Errorf("--usage-endpoint: %w", err)
	}

	poolCfg, err := pgxpool.ParseConfig(o.PostgresDSN)
	if err != nil {
		return fmt.Errorf("parse postgres dsn: %w", err)
	}
	poolCfg.MaxConns = usageEmitterMaxConns
	pool, err := newAllocatorPoolWithRetry(ctx, poolCfg)
	if err != nil {
		return fmt.Errorf("create pgx pool: %w", err)
	}
	defer pool.Close()

	if o.MetricsBindAddress != "" {
		listener, err := net.Listen("tcp", o.MetricsBindAddress)
		if err != nil {
			return fmt.Errorf("--metrics-bind-address: %w", err)
		}
		server := &http.Server{
			Handler:           usageEmitterMux(pool),
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				klog.ErrorS(err, "Usage emitter metrics server stopped")
			}
		}()
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = server.Shutdown(shutdownCtx)
		}()
		klog.InfoS("Usage emitter serving metrics", "address", listener.Addr().String())
	}

	usage.NewEmitter(pool, recorder).Run(ctx)
	return nil
}

// usageEmitterMux serves the emitter's metrics and probes. /healthz says the
// process is up; /readyz says it can reach the database it reads usage from.
func usageEmitterMux(pool *pgxpool.Pool) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/metrics", legacyregistry.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		pingCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(pingCtx); err != nil {
			http.Error(w, "postgres: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}
