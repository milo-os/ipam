package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.miloapis.com/ipam/internal/testdb"
	"go.miloapis.com/ipam/internal/usage"
)

// TestMain stops the PostgreSQL the emitter test starts.
func TestMain(m *testing.M) { testdb.TestMain(m) }

func TestUsageEmitterOptionsValidate(t *testing.T) {
	tests := []struct {
		name    string
		opts    UsageEmitterOptions
		envDSN  string
		wantErr string
	}{
		{
			name:    "no database",
			opts:    UsageEmitterOptions{UsageEndpoint: "http://collector/cloudevents"},
			wantErr: "--postgres-dsn or POSTGRES_DSN is required",
		},
		{
			name:    "no endpoint",
			opts:    UsageEmitterOptions{PostgresDSN: "postgres://ipam"},
			wantErr: "--usage-endpoint is required",
		},
		{
			name:   "database from the environment",
			opts:   UsageEmitterOptions{UsageEndpoint: "http://collector/cloudevents"},
			envDSN: "postgres://ipam",
		},
		{
			name: "both flags",
			opts: UsageEmitterOptions{PostgresDSN: "postgres://ipam", UsageEndpoint: "http://collector/cloudevents"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("POSTGRES_DSN", tt.envDSN)
			o := tt.opts
			o.Complete()
			err := o.Validate()
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			case tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr):
				t.Fatalf("Validate() = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// The emitter is a subcommand of its own: `ipam serve` must not grow the
// flag back, or the apiserver would be emitting usage again.
func TestUsageEmissionIsNotPartOfServe(t *testing.T) {
	root := NewIPAMServerCommand()

	emitter, _, err := root.Find([]string{"usage-emitter"})
	if err != nil || emitter.Name() != "usage-emitter" {
		t.Fatalf("usage-emitter subcommand not registered: %v", err)
	}
	if emitter.Flags().Lookup("usage-endpoint") == nil {
		t.Fatal("usage-emitter has no --usage-endpoint flag")
	}

	serve, _, err := root.Find([]string{"serve"})
	if err != nil {
		t.Fatal(err)
	}
	if serve.Flags().Lookup("usage-endpoint") != nil {
		t.Fatal("serve has a --usage-endpoint flag; usage is emitted by `ipam usage-emitter` only")
	}
}

func TestUsageEmitterMuxServesMetricsAndHealth(t *testing.T) {
	// No pool: /readyz is the only route that uses one, and it isn't called.
	mux := usageEmitterMux(nil)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "ipam_usage_pass_errors_total") {
		t.Fatal("/metrics does not export the usage series")
	}
}

// The process end to end: given a database and a collector, its first pass
// activates the meter, and it stops when its context is cancelled.
func TestRunUsageEmitterActivatesAndStops(t *testing.T) {
	db := testdb.Pool(t)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runUsageEmitter(ctx, &UsageEmitterOptions{
			PostgresDSN:        db.Config().ConnString(),
			UsageEndpoint:      collector.URL,
			MetricsBindAddress: "127.0.0.1:0",
		})
	}()

	deadline := time.Now().Add(30 * time.Second)
	for {
		var rows int
		if err := db.QueryRow(ctx,
			`SELECT count(*) FROM ipam_usage_watermarks WHERE meter = $1`,
			usage.PublicIPv4AddressSeconds).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows == 1 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("emitter exited before activating: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("emitter did not activate the meter within 30s")
		}
		time.Sleep(100 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runUsageEmitter() = %v, want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("emitter did not stop when its context was cancelled")
	}
}
