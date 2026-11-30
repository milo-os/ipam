// Package apiserver wires the IPAM aggregated API server. It assembles
// generic apiserver configuration with the IPAM-specific REST storages for
// IP prefix and address resources under ipam.miloapis.com/v1alpha1.
//
// Postgres is the only supported storage backend. Claim creates run
// synchronously inside a Postgres transaction so the response body includes
// the allocated CIDR / IP.
package apiserver

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.miloapis.com/billing/emission"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apiserver/pkg/registry/rest"
	genericapiserver "k8s.io/apiserver/pkg/server"
	"k8s.io/klog/v2"

	"go.miloapis.com/ipam/internal/access"
	"go.miloapis.com/ipam/internal/allocator"
	"go.miloapis.com/ipam/internal/metrics"
	"go.miloapis.com/ipam/internal/registry/ipam/ipallocation"
	"go.miloapis.com/ipam/internal/registry/ipam/ipclaim"
	"go.miloapis.com/ipam/internal/registry/ipam/ipclass"
	"go.miloapis.com/ipam/internal/registry/ipam/ippool"
	"go.miloapis.com/ipam/internal/usage"
	"go.miloapis.com/ipam/pkg/apis/ipam/install"
	"go.miloapis.com/ipam/pkg/apis/ipam/v1alpha1"
)

var (
	// Scheme defines the runtime type system for API object serialization.
	Scheme = runtime.NewScheme()
	// Codecs provides serializers for API objects.
	Codecs = serializer.NewCodecFactory(Scheme)
)

func init() {
	install.Install(Scheme)

	metav1.AddToGroupVersion(Scheme, schema.GroupVersion{Version: "v1"})

	// Register unversioned meta types required by the API machinery.
	unversioned := schema.GroupVersion{Group: "", Version: "v1"}
	Scheme.AddUnversionedTypes(unversioned,
		&metav1.Status{},
		&metav1.APIVersions{},
		&metav1.APIGroupList{},
		&metav1.APIGroup{},
		&metav1.APIResourceList{},
	)
}

// ExtraConfig extends the generic apiserver configuration with IPAM-specific
// settings.
type ExtraConfig struct {
	// PrefixAllocator drives synchronous CIDR/single-address allocation for
	// IPClaim creates. Required.
	PrefixAllocator allocator.PrefixAllocator
	// AllocatorPool is the pgx pool the allocators commit against. The claim
	// REST handlers open transactions on this pool. Required.
	AllocatorPool *pgxpool.Pool
	// PoolChecker authorises cross-project IPClaim creates via
	// SubjectAccessReview. nil bypasses the check (e.g. when no authorizer
	// is configured).
	PoolChecker access.PoolAccessChecker
	// ClassChecker authorises an IPClass that references another project's
	// class, via a "use" SubjectAccessReview against the source class. nil
	// refuses every such reference.
	ClassChecker access.ClassAccessChecker
	// ReleaseChecker authorises releasing a retained IPAllocation that has no
	// lease deadline, via a "release-unleased" SubjectAccessReview against
	// the allocation: deleting the IPAllocation, or reclaiming it with an
	// IPClaim under reclaimPolicy Delete, which frees it when that claim is
	// deleted. nil refuses every such release, like ClassChecker.
	ReleaseChecker access.UnleasedReleaseChecker
	// NamespaceChecker refuses an IPClaim whose namespace is missing or
	// terminating. nil disables it — unlike ClassChecker, which fails closed.
	NamespaceChecker access.NamespaceChecker
	// RetentionSweepInterval is how often the retention sweeper runs a pass;
	// zero disables it.
	RetentionSweepInterval time.Duration
	// RetentionSweepMode is whether the sweeper releases what is due or only
	// counts it.
	RetentionSweepMode allocator.SweepMode
	// UsageRecorder takes the usage events IPAM is billed on. nil disables
	// usage emission.
	UsageRecorder emission.Recorder
}

// Config combines generic and IPAM-specific configuration.
type Config struct {
	GenericConfig *genericapiserver.RecommendedConfig
	ExtraConfig   ExtraConfig
}

// IPAMServer is the IPAM service apiserver.
type IPAMServer struct {
	GenericAPIServer *genericapiserver.GenericAPIServer
}

type completedConfig struct {
	GenericConfig genericapiserver.CompletedConfig
	ExtraConfig   *ExtraConfig
}

// CompletedConfig prevents incomplete configuration from being used.
type CompletedConfig struct {
	*completedConfig
}

// Complete validates and fills default values for the configuration.
func (cfg *Config) Complete() CompletedConfig {
	c := completedConfig{
		cfg.GenericConfig.Complete(),
		&cfg.ExtraConfig,
	}
	return CompletedConfig{&c}
}

// New creates and initializes the IPAMServer with storage and API groups.
func (c completedConfig) New() (*IPAMServer, error) {
	genericServer, err := c.GenericConfig.New("ipam-apiserver", genericapiserver.NewEmptyDelegate())
	if err != nil {
		return nil, err
	}

	s := &IPAMServer{GenericAPIServer: genericServer}

	apiGroupInfo := genericapiserver.NewDefaultAPIGroupInfo(v1alpha1.GroupName, Scheme, metav1.ParameterCodec, Codecs)

	// Versioned codec for the synchronous-allocation REST stores. They write
	// directly into ipam_objects bypassing the standard storage layer, so they
	// need a codec that converts internal → v1alpha1 → JSON the same way the
	// standard storage path does. Reads are serviced by the standard path,
	// which uses the same codec — keeping the wire format symmetric.
	allocCodec := Codecs.LegacyCodec(v1alpha1.SchemeGroupVersion)

	// Watch exclusions are intentionally NOT configured on the postgres
	// RESTOptionsGetter for the *claim resources (ipclaims, asnclaims).
	// At first glance the AllocatingREST
	// pattern looks like it might double-emit watch events — Create writes
	// the claim row + ADDED changelog entry directly via
	// allocator.InsertObject (bypassing the embedded Store.Create), and
	// Delete writes the Releasing-phase MODIFIED entry plus the DELETED
	// entry the same way. But each of those writes is the SOLE write for
	// its event: the embedded *genericregistry.Store's Create/Delete is
	// never reached, so there is no second writer to deduplicate against.
	// The cacher's WATCH (served by the polled internal/watch.PostgresWatcher)
	// picks up exactly those single changelog entries and dispatches them to
	// subscribers — that is the watch path for claims. Status subresource
	// updates flow through the generic Store's Update, which writes one row
	// + one MODIFIED entry; AllocatingREST never writes status outside of
	// Create / Delete, so there is no double-write there either.
	//
	// Adding the claim key prefixes to SetWatchExcludedKeyPrefixes would
	// make the polled watcher SKIP those changelog rows entirely, which
	// would silently break Watch for all three claim resources (no ADDED,
	// no MODIFIED, no DELETED events ever reach clients). The exclusion
	// hook exists in pgstore for the quota-service shape where a separate
	// per-handler LISTEN connection serves claim watches; IPAM does not
	// have that — there is no Watch override on AllocatingREST, and the
	// cacher → PostgresWatcher pipeline is the only watch path.

	v1alpha1Storage := map[string]rest.Storage{}

	// IPPool — cluster-scoped, with status subresource. Root pools persist
	// directly; child pools (with spec.parentPoolRef) allocate a sub-prefix
	// from the parent pool synchronously inside Create.
	ipPoolStore, ipPoolStatusStore, err := ippool.NewIPPoolStorage(
		Scheme,
		c.GenericConfig.RESTOptionsGetter,
		c.ExtraConfig.PrefixAllocator,
		c.ExtraConfig.AllocatorPool,
		allocCodec,
	)
	if err != nil {
		return nil, fmt.Errorf("create IPPool storage: %w", err)
	}
	v1alpha1Storage["ippools"] = ipPoolStore
	v1alpha1Storage["ippools/status"] = ipPoolStatusStore

	// IPClass — cluster-scoped policy, with status subresource. No allocator: a
	// class states what an allocation should look like and allocates nothing
	// itself. The connection pool is for admission, which reads the IPPools
	// already offering themselves to the class being written.
	ipClassStore, ipClassStatusStore, err := ipclass.NewClassStorage(
		Scheme,
		c.GenericConfig.RESTOptionsGetter,
		c.ExtraConfig.ClassChecker,
		c.ExtraConfig.AllocatorPool,
	)
	if err != nil {
		return nil, fmt.Errorf("create IPClass storage: %w", err)
	}
	v1alpha1Storage["ipclasses"] = ipClassStore
	v1alpha1Storage["ipclasses/status"] = ipClassStatusStore

	// IPAllocation — namespaced. Rows are system-created by the IPClaim Create
	// handler inside the allocation transaction; the allocator and pool are
	// for Delete, which frees the address a retained allocation still holds.
	ipAllocStore, ipAllocStatusStore, err := ipallocation.NewAllocationStorage(
		Scheme,
		c.GenericConfig.RESTOptionsGetter,
		c.ExtraConfig.PrefixAllocator,
		c.ExtraConfig.AllocatorPool,
		c.ExtraConfig.ReleaseChecker,
	)
	if err != nil {
		return nil, fmt.Errorf("create IPAllocation storage: %w", err)
	}
	v1alpha1Storage["ipallocations"] = ipAllocStore
	v1alpha1Storage["ipallocations/status"] = ipAllocStatusStore

	// IPClaim — namespaced, with status subresource. Synchronous allocation
	// against an IPPool; produces an IPAllocation in the same transaction.
	ipClaimStore, ipClaimStatusStore, err := ipclaim.NewAllocatingStorage(
		Scheme,
		c.GenericConfig.RESTOptionsGetter,
		c.ExtraConfig.PrefixAllocator,
		c.ExtraConfig.AllocatorPool,
		allocCodec,
		c.ExtraConfig.PoolChecker,
		c.ExtraConfig.NamespaceChecker,
		c.ExtraConfig.ReleaseChecker,
	)
	if err != nil {
		return nil, fmt.Errorf("create IPClaim storage: %w", err)
	}
	v1alpha1Storage["ipclaims"] = ipClaimStore
	v1alpha1Storage["ipclaims/status"] = ipClaimStatusStore

	apiGroupInfo.VersionedResourcesStorageMap["v1alpha1"] = v1alpha1Storage

	if err := s.GenericAPIServer.InstallAPIGroup(&apiGroupInfo); err != nil {
		return nil, err
	}

	if err := s.addRetentionSweeper(c.ExtraConfig); err != nil {
		return nil, err
	}

	if err := s.addUsageEmitter(c.ExtraConfig); err != nil {
		return nil, err
	}

	klog.Info("IPAM server initialized successfully")
	return s, nil
}

// addRetentionSweeper runs the retention sweeper in this process, from a
// post-start hook, so it starts once the server is serving and stops with it.
//
// Every replica runs the loop. Each pass is taken by whichever replica gets
// the sweep's Postgres advisory lock (see allocator.Sweeper), so there is no
// leader to elect and no separate deployable, and a replica that dies takes
// its lock with its session. The hook's context is cancelled at shutdown,
// which ends the loop between passes; a pass in flight finishes or rolls back
// its current pool transaction, so nothing is left half-swept.
func (s *IPAMServer) addRetentionSweeper(cfg *ExtraConfig) error {
	if cfg.RetentionSweepInterval <= 0 {
		metrics.RetentionSweepInterval.Set(0)
		metrics.RetentionSweepEnforcing.Set(0)
		klog.InfoS("Retention sweeper disabled")
		return nil
	}
	sweeper := allocator.NewSweeper(cfg.AllocatorPool, cfg.RetentionSweepMode)
	interval := cfg.RetentionSweepInterval
	return s.GenericAPIServer.AddPostStartHook("ipam-retention-sweeper", func(hookCtx genericapiserver.PostStartHookContext) error {
		go sweeper.Run(hookCtx.Context, interval)
		return nil
	})
}

// addUsageEmitter runs the usage emitter in this process, from a post-start
// hook, like the retention sweeper: every replica runs the loop and a Postgres
// advisory lock gives each pass to one of them (see usage.Emitter).
func (s *IPAMServer) addUsageEmitter(cfg *ExtraConfig) error {
	if cfg.UsageRecorder == nil {
		klog.InfoS("Usage emission disabled")
		return nil
	}
	emitter := usage.NewEmitter(cfg.AllocatorPool, cfg.UsageRecorder)
	return s.GenericAPIServer.AddPostStartHook("ipam-usage-emitter", func(hookCtx genericapiserver.PostStartHookContext) error {
		go emitter.Run(hookCtx.Context)
		return nil
	})
}

// Run starts the server and blocks until the context is cancelled.
func (s *IPAMServer) Run(ctx context.Context) error {
	return s.GenericAPIServer.PrepareRun().RunWithContext(ctx)
}
