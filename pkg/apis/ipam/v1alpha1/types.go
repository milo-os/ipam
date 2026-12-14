package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// IPFamily identifies an IP address family.
// +kubebuilder:validation:Enum=IPv4;IPv6
type IPFamily string

const (
	IPv4 IPFamily = "IPv4"
	IPv6 IPFamily = "IPv6"
)

// AddressScope says whether addresses are publicly routable or private.
// +kubebuilder:validation:Enum=Public;Private
type AddressScope string

const (
	AddressScopePublic  AddressScope = "Public"
	AddressScopePrivate AddressScope = "Private"
)

// PoolSelectionStrategy chooses WHICH POOL serves a claim, when several pools
// back one class. It is set on IPClass.
//
// It is a separate type from AllocationStrategy, which chooses which free block
// is taken from inside a pool, and the two must not be merged. A pool-level
// strategy reads the allocation set it already holds and can answer anything
// about it. A class-level strategy sees only each pool's published status, so
// it cannot select on contiguous headroom. Sharing one enum would offer values
// that only one of the two can implement.
//
// +kubebuilder:validation:Enum=FirstFit;LeastUtilized
type PoolSelectionStrategy string

const (
	// PoolFirstFit takes the first pool by storage key. Deterministic across
	// callers, and it lets an operator steer allocation by naming pools in the
	// order they want them filled. The default.
	PoolFirstFit PoolSelectionStrategy = "FirstFit"
	// PoolLeastUtilized spreads claims across pools, which is what an operator
	// wants when several pools back one class and no single one should fill
	// first.
	PoolLeastUtilized PoolSelectionStrategy = "LeastUtilized"
)

// AllocationStrategy chooses WHICH FREE BLOCK is taken from inside a pool. It
// is set on IPPool.
//
// BestFit is available here and not in PoolSelectionStrategy: this operates on
// the allocation set the allocator already has in hand, so "the smallest region
// that fits" is answerable without an extra read. See PoolSelectionStrategy.
//
// NextFit gives out the block after the last one the pool gave, so a freed
// block goes back into use last. A pool can use it only when it gives out one
// block size.
//
// +kubebuilder:validation:Enum=FirstFit;BestFit;LeastUtilized;NextFit
type AllocationStrategy string

const (
	FirstFit      AllocationStrategy = "FirstFit"
	BestFit       AllocationStrategy = "BestFit"
	LeastUtilized AllocationStrategy = "LeastUtilized"
	NextFit       AllocationStrategy = "NextFit"
)

// ReclaimPolicy controls disposition of the underlying allocation when a
// claim is deleted.
// +kubebuilder:validation:Enum=Delete;Retain
type ReclaimPolicy string

const (
	ReclaimDelete ReclaimPolicy = "Delete"
	ReclaimRetain ReclaimPolicy = "Retain"
)

// ClaimPhase is the high-level lifecycle phase of a claim.
// +kubebuilder:validation:Enum=Pending;Bound;Releasing;Error
type ClaimPhase string

const (
	ClaimPending   ClaimPhase = "Pending"
	ClaimBound     ClaimPhase = "Bound"
	ClaimReleasing ClaimPhase = "Releasing"
	ClaimError     ClaimPhase = "Error"
)

// AllocationPhase is the high-level lifecycle phase of an IPAllocation.
// +kubebuilder:validation:Enum=Pending;Ready;Exhausted;Error
type AllocationPhase string

const (
	AllocationPending   AllocationPhase = "Pending"
	AllocationReady     AllocationPhase = "Ready"
	AllocationExhausted AllocationPhase = "Exhausted"
	AllocationError     AllocationPhase = "Error"
)

// PoolPhase is the high-level lifecycle phase of an IPPool.
// +kubebuilder:validation:Enum=Pending;Ready;Exhausted;Error
type PoolPhase string

const (
	PoolPending   PoolPhase = "Pending"
	PoolReady     PoolPhase = "Ready"
	PoolExhausted PoolPhase = "Exhausted"
	PoolError     PoolPhase = "Error"
)

// ClassPhase is the high-level lifecycle phase of an IPClass.
// +kubebuilder:validation:Enum=Pending;Ready;Error
type ClassPhase string

const (
	ClassPending ClassPhase = "Pending"
	ClassReady   ClassPhase = "Ready"
	ClassError   ClassPhase = "Error"
)

// IsDefaultClassAnnotation marks a class as the default for its address
// family. A claim naming no class gets the default for the family it
// requested. At most one class per family may carry this.
const IsDefaultClassAnnotation = "ipam.miloapis.com/is-default-class"

// LocalRef references another IPAM object in the same namespace by name.
type LocalRef struct {
	Name string `json:"name"`
}

// ObjectRef is an opaque cross-API reference.
type ObjectRef struct {
	APIGroup  string `json:"apiGroup"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

// ScopeRef identifies one participant in a claim's scope — the network a
// claim is made for, the location it lives in, or anything else a class names
// as a role. The allocator never interprets these; it compares them.
//
// Refs are opaque by construction: the service imports no consumer types and
// resolves nothing. A name is enough to distinguish spaces, because every
// claim is already scoped to a project and a name is unique within one.
type ScopeRef struct {
	APIGroup string `json:"apiGroup"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
}

// ClassSourceRef names a class in another project.
//
// The project is explicit rather than implied by server configuration, so which
// project a class comes from is a fact stated on the object and visible to
// anyone who can read it.
//
// Naming another project's class requires the ipam.miloapis.com/ipclasses.use
// permission on it, checked when the referencing class is created.
type ClassSourceRef struct {
	Project string `json:"project"`
	Name    string `json:"name"`
}

// PrefixLengthRange bounds the sizes a claim of a class may request. A
// fixed-size class sets Min and Max equal.
type PrefixLengthRange struct {
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=128
	Min int32 `json:"min"`
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=128
	Max int32 `json:"max"`
}

// InternalRouting describes what routing does with an address inside its
// location.
// +kubebuilder:validation:Enum=None;Host
type InternalRouting string

const (
	InternalRoutingNone InternalRouting = "None"
	InternalRoutingHost InternalRouting = "Host"
)

// ExternalRouting describes what routing does with an address beyond its
// location.
// +kubebuilder:validation:Enum=None;Aggregate
type ExternalRouting string

const (
	ExternalRoutingNone      ExternalRouting = "None"
	ExternalRoutingAggregate ExternalRouting = "Aggregate"
)

// RoutingSpec states advertisement inside a location and beyond it separately,
// because the two are frequently opposite: a per-instance address is a
// distinct route within its location and must never appear outside it — only
// the covering block leaves.
//
// An aggregate must be originated with a discard route. A class advertising an
// aggregate it cannot fully resolve blackholes the unallocated space inside it.
type RoutingSpec struct {
	// +optional
	Internal InternalRouting `json:"internal,omitempty"`
	// +optional
	External ExternalRouting `json:"external,omitempty"`
}

// ReservationSpec withholds positions at the edges of a pool, counted in units
// of UnitPrefixLength. Each reserved position becomes a real allocation held
// by the pool, so reserved space has an owner, appears in utilization, and can
// be programmed. It is inventory, not an invisible hole.
//
// Reservations live on the pool rather than on a class because the pool is the
// thing being carved: one reservation per pool, not one per address space
// carved from it. Classes with no parent — which have no provisioning class to
// host the field — are covered by the same mechanism as classes that do.
type ReservationSpec struct {
	// +optional
	// +kubebuilder:validation:Minimum=0
	Leading int32 `json:"leading,omitempty"`
	// +optional
	// +kubebuilder:validation:Minimum=0
	Trailing int32 `json:"trailing,omitempty"`
	// UnitPrefixLength is the block size a reserved position occupies. It must
	// be set whenever Leading or Trailing is non-zero; the pool cannot infer it,
	// since pools serve classes of differing allocation sizes.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=128
	UnitPrefixLength int32 `json:"unitPrefixLength,omitempty"`
}

// AllocationSpec configures sub-allocation behaviour for a pool.
type AllocationSpec struct {
	MinPrefixLength int                `json:"minPrefixLength,omitempty"`
	MaxPrefixLength int                `json:"maxPrefixLength,omitempty"`
	Strategy        AllocationStrategy `json:"strategy,omitempty"`
}

// PoolCapacity reports a pool's address counts EXACTLY, as decimal strings.
//
// Strings because these are not int64 quantities. A /20 of IPv6 holds 2^108
// addresses — thirty-three digits — so an integer field would report a ceiling
// rather than a count, and two such ceilings divided give a ratio that means
// nothing.
//
// The cost is that a client wanting a percentage must do arbitrary-precision
// arithmetic. utilizationPercent exists so that most do not have to: it is the
// same measurement, already reduced. Use the counts when you need exactness,
// the percentage when you need a number to show someone.
//
// Every figure counts addresses of the pool's own range, never allocations. An
// address held by several allocations counts once: a class whose uniqueWithin
// includes the network lets two networks each bind the same address from one
// pool, and that address is one allocated address, not two. allocated +
// available == total always holds, and an address leaves allocated only when
// its last holder releases it. Retained allocations still hold their
// addresses. To count bindings rather than addresses, list IPAllocations with
// the field selector spec.poolRef.name.
//
// Decimal digits only — no sign, no exponent, no units. An empty string means
// the figure has not been computed, which is distinct from "0".
type PoolCapacity struct {
	// total is the number of addresses in the pool's range.
	// +optional
	// +kubebuilder:validation:Pattern=`^[0-9]+$`
	Total string `json:"total,omitempty"`
	// allocated is the number of the pool's addresses held by at least one
	// allocation, in any address space. It is not the number of allocations.
	// +optional
	// +kubebuilder:validation:Pattern=`^[0-9]+$`
	Allocated string `json:"allocated,omitempty"`
	// available is total minus allocated: the addresses no allocation holds.
	// +optional
	// +kubebuilder:validation:Pattern=`^[0-9]+$`
	Available string `json:"available,omitempty"`
}

// Visibility values for IPPool.spec.visibility.
const (
	VisibilityPlatform string = "platform"
	VisibilityConsumer string = "consumer"
	VisibilityShared   string = "shared"
)

// ----------------------------------------------------------------------------
// IPClass — operator-defined policy naming a kind of address space.
// ----------------------------------------------------------------------------

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,shortName=ipclass
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Family",type=string,JSONPath=`.spec.ipFamily`
// +kubebuilder:printcolumn:name="Parent",type=string,JSONPath=`.spec.parentClassName`
// +kubebuilder:printcolumn:name="Default Length",type=integer,JSONPath=`.spec.defaultPrefixLength`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +genclient
// +genclient:nonNamespaced

// IPClass is the policy object a consumer names to get an address. It carries
// only what the allocator needs to hand one out: which space it comes from,
// and what it must not collide with. Nothing on a class selects an allocation
// — a claim binds one when it is created.
//
// Consumers name a class and never a pool, a CIDR, a prefix length, or a
// region. Those are operator concerns and stay on this side of the boundary.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type IPClass struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   IPClassSpec   `json:"spec,omitempty"`
	Status IPClassStatus `json:"status,omitempty"`
}

type IPClassSpec struct {
	// Source makes this class a reference to a class in another project rather
	// than a definition of its own. The referenced class holds the policy; this
	// object says only that the project may consume it.
	//
	// A claim naming this class resolves through Source and allocates against
	// the referenced class, so two projects referencing one class share its pool
	// and its address space whatever they call it locally. Pool identity keys
	// off the referenced class, never the local name.
	//
	// Every other field in this spec must be empty when Source is set. A
	// reference that could restate UniqueWithin or PoolPer would be a copy, and
	// two copies that drift redefine an address space they share — the failure
	// is two holders of one address, on the success path, with each object valid
	// in its own project.
	//
	// No pool may name a class that sets this in IPPool.spec.classNames.
	// Backing belongs to the class holding the definition; a reference that
	// could be backed would let its project inject capacity into a class the
	// claim reports as someone else's.
	// +optional
	Source *ClassSourceRef `json:"source,omitempty"`

	// IPFamily is the single address family this class hands out. Required and
	// immutable. Dual-stack is two classes, never one.
	IPFamily IPFamily `json:"ipFamily"`

	// AddressScope says whether this class hands out publicly routable or
	// private addresses. Empty states neither. May be set once on a class that
	// has none; immutable after that.
	// +optional
	AddressScope AddressScope `json:"addressScope,omitempty"`

	// ParentClassName is the class whose allocations this one carves from,
	// resolved in this class's own project. Empty means allocations come from
	// the pools that offer this class directly via IPPool.spec.classNames.
	//
	// Immutable: changing it strands every existing allocation outside its
	// declared ancestry.
	// +optional
	ParentClassName string `json:"parentClassName,omitempty"`

	// PoolPer names the scope roles that determine how many pools this class
	// provisions: one pool per distinct combination of these references. It
	// appears only on classes named as a parent by some other class, because
	// only a parent provisions pools — a leaf class binds allocations directly.
	//
	// This is a constraint, not a lookup. It backs a unique index, so two
	// simultaneous claims observing no pool cannot both create one.
	//
	// The role name "project" is RESERVED and names the CONSUMING project — the
	// project whose claim triggered provisioning. It is the one role a claim
	// does not supply: its value is read off the request, so it cannot be
	// spoofed by a scope reference, and it never appears in
	// status.requiredScopeRoles.
	//
	//	poolPer: [location]           one pool per location, shared by every
	//	                              consumer — what announceable public IPv4
	//	                              requires, since per-consumer blocks would
	//	                              exhaust the aggregate after one block per
	//	                              project instead of one per location
	//	poolPer: [location, project]  one pool per location per consumer — what
	//	                              a per-tenant prefix requires
	//	poolPer: [project]            one pool per consumer, on no other axis
	//	poolPer: []                   one pool for the class
	//
	// SHARING IS THE DEFAULT, AND SEPARATION IS OPT-IN. If "project" is not
	// listed, every consuming project shares ONE pool for a given combination
	// of the other roles: two projects that each claim with the same scope draw
	// from the same prefix. A class that must keep each tenant's address space
	// separate has to name "project"; nothing else in the class does it, and no
	// other field implies it.
	//
	// Get it right the first time. PoolPer is immutable, and the pools it has
	// already identified are never renumbered, so a class that shares when it
	// should not have cannot be corrected — it has to be replaced, and every
	// pool it provisioned rebuilt. Creating a provisioning class without
	// "project" returns a warning saying so.
	//
	// "project" is rejected in UniqueWithin, which is already implicitly
	// per-project: an address space qualifies each reference by the claiming
	// project, so a network named "default" in two projects is already two
	// spaces.
	// +optional
	// +listType=atomic
	PoolPer []string `json:"poolPer,omitempty"`

	// UniqueWithin states what defines one independent address space: two
	// allocations may hold the same address if, and only if, they differ in one
	// of these references. Empty — the default and the strictest — means one
	// space platform-wide.
	//
	// Setting it wider than the parent already requires is safe and wasteful.
	// Setting it narrower is how two holders end up with one address, which
	// shared per-location IPv4 tenant space wants and nothing else does.
	//
	// Immutable: this field states the guarantee, and the allocator's search
	// follows from it.
	// +optional
	// +listType=atomic
	UniqueWithin []string `json:"uniqueWithin,omitempty"`

	// AllowedPrefixLengths bounds the sizes a claim of this class may request.
	// +optional
	AllowedPrefixLengths *PrefixLengthRange `json:"allowedPrefixLengths,omitempty"`

	// DefaultPrefixLength is the size used when a claim asks for none.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=128
	DefaultPrefixLength int32 `json:"defaultPrefixLength,omitempty"`

	// Reservations are applied to every pool this class provisions for its
	// children. It exists because a cascade-provisioned pool has no author to
	// state reservations on it: the subnet a claim conjures on first use is
	// built by the allocator, so "reserve the first /96 of each subnet for the
	// gateway" can only be said here, on the class that provisions subnets.
	//
	// Operator-authored pools state their own reservations on the pool
	// instead. A pool that carries both keeps its own — the pool is the more
	// specific statement, and an operator who wrote a reservation by hand
	// meant it.
	//
	// Meaningful only alongside PoolPer, since a class that provisions no
	// pools has nothing to apply this to.
	// +optional
	Reservations *ReservationSpec `json:"reservations,omitempty"`

	// Routing describes what the network does with addresses of this class.
	// +optional
	Routing RoutingSpec `json:"routing,omitempty"`

	// Strategy selects WHICH POOL serves a claim when several back this class.
	// Not to be confused with IPPool.spec.allocation.strategy, which selects
	// which free block is taken from inside the chosen pool.
	// +optional
	Strategy PoolSelectionStrategy `json:"strategy,omitempty"`

	// ReclaimPolicy is the default disposition of an allocation when its claim
	// is deleted. A claim may override it, but a claim overriding Delete with
	// Retain is refused unless a lease bounds the retention: this class's
	// RetentionLease, or the MaxRetentionLease of the pool the claim lands in.
	// Retain set here is the class owner's decision and needs no lease.
	// +optional
	ReclaimPolicy ReclaimPolicy `json:"reclaimPolicy,omitempty"`

	// RetentionLease bounds how long an allocation of this class may stay
	// retained after its claim is deleted, before the service releases it.
	//
	// Unset means no expiry: a retained address is held until its IPAllocation
	// is deleted or a claim of the same name takes it back. That is the
	// default deliberately — shipping a lease that defaults to on would
	// reclaim addresses in existing deployments that nobody asked to have
	// reclaimed.
	//
	// A claim cannot override this. A claim already overrides ReclaimPolicy;
	// letting the holder also set its own expiry hands the scarce-space
	// decision back to the party that wants to consume it, and retention the
	// holder can extend indefinitely is not a lease.
	//
	// On a class whose ReclaimPolicy is Delete, this is also what lets a claim
	// override it to Retain: with no lease here and no cap on the pool, the
	// override is refused with reason RetentionLeaseRequired.
	//
	// The effective lease is the shorter of this and the pool's
	// MaxRetentionLease. It is fixed when the claim is deleted and shown as
	// the IPAllocation's status.expiresAt; changing this field later does not
	// move a deadline already set.
	//
	// When the lease runs out the address is released: on a retention sweeper
	// pass shortly after the deadline, usually the next, the IPAllocation is
	// deleted and the address returns to the pool. A pass skips a pool a live
	// claim holds, and leaves it for a later one.
	// +optional
	RetentionLease *metav1.Duration `json:"retentionLease,omitempty"`

	// Provisioner names the component responsible for realising allocations of
	// this class, for classes whose addresses require action beyond
	// bookkeeping. Empty means the IPAM service itself.
	// +optional
	Provisioner string `json:"provisioner,omitempty"`

	// Parameters carries provisioner-specific configuration, opaque to IPAM.
	// +optional
	Parameters map[string]string `json:"parameters,omitempty"`
}

type IPClassStatus struct {
	// Phase reports whether the class was accepted. A class is validated
	// synchronously at admission, so a stored class is a valid one and this is
	// always Ready; a class that fails validation is rejected and never stored.
	// Conditions carries the same fact in the form a controller should read.
	// +optional
	Phase ClassPhase `json:"phase,omitempty"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type IPClassList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []IPClass `json:"items"`
}

// ----------------------------------------------------------------------------
// IPPool — cluster-scoped allocatable address space.
// ----------------------------------------------------------------------------

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster,shortName=ippool
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="CIDR",type=string,JSONPath=`.status.allocatedCIDR`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Family",type=string,JSONPath=`.status.ipFamily`
// +kubebuilder:printcolumn:name="Util%",type=integer,JSONPath=`.status.utilizationPercent`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +genclient
// +genclient:nonNamespaced

// IPPool is an allocatable address space. Root pools declare a CIDR directly;
// child pools carve a sub-prefix from a parent pool.
//
// A pool is durable infrastructure. Operators author root pools and offer them
// to classes; the allocator provisions child pools on demand, triggered by a
// claim but not owned by one — a pool outlives the claim that caused it.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type IPPool struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   IPPoolSpec   `json:"spec,omitempty"`
	Status IPPoolStatus `json:"status,omitempty"`
}

type IPPoolSpec struct {
	// CIDR is the range a root pool hands out from. A child pool leaves it
	// empty: its range is carved from its parent and reported in
	// status.allocatedCIDR.
	//
	// Two ROOT pools of the same tenant may not overlap, and a create that would
	// overlap is refused with 409. The reason is not tidiness: address
	// uniqueness is enforced *within a pool*, so two roots over one range hand
	// the same address to unrelated claims and nothing downstream notices. See
	// internal/registry/ipam/ippool/rootoverlap.go.
	//
	// Overlap *inside* a pool is a different thing and is legitimate — that is
	// what IPClass.spec.uniqueWithin is for, and two networks sharing a
	// per-location range are expected to hold the same address.
	//
	// +optional
	CIDR string `json:"cidr,omitempty"`
	// +optional
	IPFamily IPFamily `json:"ipFamily,omitempty"`
	// ParentPoolRef names the pool this one is carved from. Empty on root
	// pools, which declare a CIDR instead.
	// +optional
	ParentPoolRef *LocalRef `json:"parentPoolRef,omitempty"`
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=128
	PrefixLength int `json:"prefixLength,omitempty"`

	// ClassNames are the classes this pool offers itself to. A claim naming one
	// of these classes may draw from this pool, subject to family and scope
	// agreement. Operator-authored pools set this; it is how capacity is
	// published to consumers without naming them.
	//
	// A pool backs a class only when the two are in the same project. This
	// field is a pool volunteering itself, written by the pool's owner, so on
	// its own it is not consent: without the same-project rule, any tenant able
	// to create an IPPool in their own project could list a popular class name
	// here and start receiving other tenants' claims — learning that each claim
	// happened, choosing the address it received, and holding the range it came
	// from. Naming a class in another project is rejected at write time, and
	// discovery applies the same rule at read time.
	// +optional
	// +listType=set
	ClassNames []string `json:"classNames,omitempty"`

	// ClassRef names the class that provisioned this pool, set by the allocator
	// on pools it creates during a cascade and empty on operator-authored
	// pools. It records which class's configuration this pool was built from.
	// +optional
	ClassRef *LocalRef `json:"classRef,omitempty"`

	// Scope is the combination of references this pool exists for, keyed by
	// role. On a cascade-provisioned pool it is the projection of the
	// triggering claim's scope onto the provisioning class's PoolPer. On an
	// operator-authored pool it declares the pool's own constraints — a pool
	// with scope.location set serves only claims from that location.
	//
	// This map backs the unique index that makes concurrent provisioning safe.
	// +optional
	Scope map[string]ScopeRef `json:"scope,omitempty"`

	// Reservations withholds positions at the edges of this pool. See
	// ReservationSpec — reserved positions become real allocations held by the
	// pool, not invisible holes.
	// +optional
	Reservations *ReservationSpec `json:"reservations,omitempty"`

	// MaxRetentionLease caps how long any allocation drawn from this pool may
	// stay retained, whatever the class asks for. The effective lease is the
	// shorter of the two.
	//
	// The cap lives here because the pool is the thing that runs out. A class
	// declaring a long lease on scarce public space is asking the pool to bear
	// a cost the class does not pay, so the ceiling belongs on the object that
	// owns the scarcity rather than on the one that wants to consume it.
	//
	// Unset means the class's lease applies unchanged.
	//
	// A cap here also admits claims that override a Delete class to Retain
	// when the class sets no lease of its own; without one, such a claim is
	// refused with reason RetentionLeaseRequired.
	//
	// Unlike a class's lease, lowering this applies to what the pool already
	// retains: every deadline the new cap cuts short is brought forward to
	// retention plus the cap. Raising or removing it moves no deadline back.
	//
	// When the lease runs out the address is released: on a retention sweeper
	// pass shortly after the deadline, usually the next, the IPAllocation is
	// deleted and the address returns to the pool. A pass skips a pool a live
	// claim holds, and leaves it for a later one.
	// +optional
	MaxRetentionLease *metav1.Duration `json:"maxRetentionLease,omitempty"`

	// +optional
	Allocation AllocationSpec `json:"allocation,omitempty"`
	// Visibility controls whether a project other than this pool's owner may
	// draw from it. Only "shared" opens it; every other value, including unset,
	// keeps the pool to its own project. A shared pool is still subject to the
	// "use" authorization check, so sharing publishes a pool rather than
	// granting it.
	// +optional
	// +kubebuilder:validation:Enum=platform;consumer;shared
	Visibility string `json:"visibility,omitempty"`
}

type IPPoolStatus struct {
	// +optional
	Phase PoolPhase `json:"phase,omitempty"`
	// +optional
	AllocatedCIDR string `json:"allocatedCIDR,omitempty"`
	// ipFamily is the effective address family of this pool: taken from
	// spec.ipFamily on root pools and derived from the carved
	// status.allocatedCIDR on child pools.
	// +optional
	IPFamily IPFamily `json:"ipFamily,omitempty"`
	// ScopeDigest is the canonical digest of spec.scope, computed by the
	// server. It is the value the uniqueness index is built on; surfacing it
	// makes "why did these two claims land in different pools" answerable
	// without reading the database.
	// +optional
	ScopeDigest string `json:"scopeDigest,omitempty"`
	// +optional
	Capacity PoolCapacity `json:"capacity,omitempty"`
	// utilizationPercent is the allocated share of the pool's address space,
	// 0–100, computed with arbitrary-precision arithmetic so it is accurate for
	// both IPv4 and IPv6, and rounded to four decimal places. It is
	// capacity.allocated over capacity.total, so an address held in several
	// address spaces counts once and the figure never exceeds 100.
	//
	// A float because an integer percent is useless at the scale pools are
	// sized for: 256 addresses out of a /12 is 0.024%, which truncated to 0 and
	// read as "nothing allocated" on a pool holding sixteen claims. Four
	// decimals keeps a single address in a /12 visible.
	//
	// Kubernetes API conventions discourage floating point because it does not
	// round-trip reliably across every serializer. That applies to this field
	// and is accepted deliberately: IPAM is an aggregated apiserver serving
	// JSON, the alternative encodings (a scaled integer such as per-million, or
	// a resource.Quantity) are materially harder to read for the audience that
	// reads this field, and the exact address counts in capacity remain
	// available for anyone who needs a number that cannot drift.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	UtilizationPercent float64 `json:"utilizationPercent"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type IPPoolList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []IPPool `json:"items"`
}

// ----------------------------------------------------------------------------
// IPAllocation — namespace-scoped, system-created allocation record.
// ----------------------------------------------------------------------------

// AllocationPurpose distinguishes an address handed to a claim from space held
// out of circulation, and — among the latter — why it is held.
//
// The allocator's search does not read this beyond `purpose != Claim`: every
// non-Claim value is scope-independent, because the space is genuinely gone
// from every address space carved from the pool rather than from only the one
// whose claim triggered it. The distinction between the non-Claim values
// exists for lifecycle, not for allocation — a pool's own reservations are not
// claims against it, and a delete guard that cannot tell them apart makes any
// pool with reservations undeletable.
// +kubebuilder:validation:Enum=Claim;Reservation;PoolCarve
type AllocationPurpose string

const (
	// PurposeClaim is an allocation bound to an IPClaim.
	PurposeClaim AllocationPurpose = "Claim"
	// PurposeReservation is an allocation held by the pool itself to satisfy
	// spec.reservations. It has no claim and is never handed out.
	PurposeReservation AllocationPurpose = "Reservation"
	// PurposePoolCarve is the block a child pool occupies in its parent. It is
	// released when the child pool is deleted, which is what separates it from
	// a reservation: a reservation outlives everything except a change to the
	// pool's own spec.
	PurposePoolCarve AllocationPurpose = "PoolCarve"
)

// +kubebuilder:object:root=true
// +kubebuilder:resource:shortName=ipalloc
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="CIDR",type=string,JSONPath=`.status.allocatedCIDR`
// +kubebuilder:printcolumn:name="Class",type=string,JSONPath=`.spec.className`
// +kubebuilder:printcolumn:name="Pool",type=string,JSONPath=`.spec.poolRef.name`
// +kubebuilder:printcolumn:name="Claim",type=string,JSONPath=`.spec.claimRef.name`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Expires",type=date,JSONPath=`.status.expiresAt`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +genclient

// IPAllocation records an address or block handed out of an IPPool. It is
// created by the system, never by a consumer.
//
// An allocation may outlive the claim that created it: a claim released under
// ReclaimPolicy Retain leaves its allocation in place with ClaimRef cleared,
// still held and still counted against its holder. A claim created again under
// the same name in the same namespace takes it back. Its retention lease, if
// its class or pool sets one, is fixed when the claim is deleted and shown as
// status.expiresAt. Once that deadline passes, the retention sweeper releases
// the allocation on a pass shortly after it, usually the next: the
// IPAllocation is deleted and its address returns to the pool. A pass skips a
// pool a live claim holds, and leaves it for a later one. With no lease, it is
// held until it is deleted or reclaimed.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type IPAllocation struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   IPAllocationSpec   `json:"spec,omitempty"`
	Status IPAllocationStatus `json:"status,omitempty"`
}

type IPAllocationSpec struct {
	IPFamily IPFamily `json:"ipFamily"`
	PoolRef  LocalRef `json:"poolRef"`

	// ClassName is the class this allocation was handed out under. Empty on
	// reservations, which belong to a pool rather than to a class.
	// +optional
	ClassName string `json:"className,omitempty"`

	// Purpose distinguishes a claim-bound allocation from a pool-held
	// reservation.
	// +optional
	Purpose AllocationPurpose `json:"purpose,omitempty"`

	// ClaimRef names the claim currently bound to this allocation. Nil on
	// reservations, and nil on a retained allocation whose claim has been
	// deleted — which is what makes retention visible rather than inferred.
	// Set again when a claim of the same name is recreated and reclaims it.
	// +optional
	ClaimRef *LocalRef `json:"claimRef,omitempty"`

	// Scope is the address space this allocation belongs to, keyed by role: the
	// claim's scope projected onto the class's UniqueWithin. Two allocations
	// may hold the same address only if their scopes differ.
	// +optional
	Scope map[string]ScopeRef `json:"scope,omitempty"`

	// ReclaimPolicy is the effective policy for this allocation, resolved from
	// the class and any claim override at bind time. It is recorded here
	// because the allocation outlives the claim that chose it.
	// +optional
	ReclaimPolicy ReclaimPolicy `json:"reclaimPolicy,omitempty"`

	// OwnerRef is the opaque consumer object this allocation is held for. It
	// survives claim deletion under Retain, so a retained address still has an
	// attributable holder for quota and for cleanup.
	// +optional
	OwnerRef *ObjectRef `json:"ownerRef,omitempty"`
}

type IPAllocationStatus struct {
	// +optional
	Phase AllocationPhase `json:"phase,omitempty"`
	// +optional
	AllocatedCIDR string `json:"allocatedCIDR,omitempty"`
	// Address is the single address form of AllocatedCIDR, set whenever the
	// allocated block holds exactly one address (a /32 or a /128).
	// +optional
	Address string `json:"address,omitempty"`
	// ScopeDigest is the canonical digest of spec.scope, computed by the
	// server — the value uniqueness is enforced on.
	// +optional
	ScopeDigest string `json:"scopeDigest,omitempty"`
	// RetainedAt is when the claim this allocation was bound to was deleted
	// under reclaimPolicy Retain. Unset while a claim holds the allocation,
	// and cleared when a recreated claim reclaims it.
	// +optional
	RetainedAt *metav1.Time `json:"retainedAt,omitempty"`
	// ExpiresAt is when the retention lease of a retained allocation runs
	// out: retention plus the shorter of its class's retentionLease and its
	// pool's maxRetentionLease, rounded up to the whole second and fixed at
	// retention. It is exactly when a release would happen, and never before
	// the full lease. Lowering the pool's
	// maxRetentionLease later brings it forward; nothing pushes it back.
	// Unset when no lease applies, and while a claim holds the allocation.
	//
	// Once this deadline passes, the retention sweeper releases the
	// allocation on a pass shortly after it, usually the next: this
	// IPAllocation is deleted and the address returns to the pool, unless a
	// recreated claim reclaims it first. A pass skips a pool a live claim
	// holds, and leaves it for a later one.
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`
	// Conditions include Retained, which is True while the allocation is
	// held with no claim (reason LeaseActive, NoLease or LeasePending) and
	// False once a recreated claim takes it back (reason Reclaimed).
	//
	// Status is written only by the server; the status subresource is
	// read-only.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// The condition an IPAllocation reports its retention by, and its reasons.
const (
	// AllocationConditionRetained is True while the allocation is held with
	// no claim bound to it, and False once a recreated claim reclaims it.
	AllocationConditionRetained = "Retained"

	// RetainedReasonLeaseActive: retained, with a lease that runs out at
	// status.expiresAt.
	RetainedReasonLeaseActive = "LeaseActive"
	// RetainedReasonNoLease: retained, and neither the class nor the pool
	// sets a lease, so nothing will release it on a schedule.
	RetainedReasonNoLease = "NoLease"
	// RetainedReasonLeasePending: retained, but the lease could not be
	// evaluated when the claim was deleted. The retention sweeper evaluates
	// it on its next pass.
	RetainedReasonLeasePending = "LeasePending"
	// RetainedReasonReclaimed: a claim recreated under the retaining claim's
	// name took the allocation back.
	RetainedReasonReclaimed = "Reclaimed"
)

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type IPAllocationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []IPAllocation `json:"items"`
}

// ----------------------------------------------------------------------------
// IPClaim — a long-lived request for an address of a named class.
// ----------------------------------------------------------------------------

// ClaimTarget selects WHAT a claim binds: a block carved out of the range its
// class holds for the scope it was made for, or that whole range.
//
// The two are the same address space seen from either side. A Block claim of a
// child class carves from the range its parent class holds; a ScopeRange claim
// binds that range itself. Which is why this is a field on the claim rather
// than a resource of its own: entitlement, quota, retention and release all
// mean the same thing for both, and a second kind would restate every one of
// them.
// +kubebuilder:validation:Enum=Block;ScopeRange
type ClaimTarget string

const (
	// TargetBlock binds a block from inside the range the claim's class draws
	// from. The default, and what every claim written before this field
	// existed asks for.
	TargetBlock ClaimTarget = "Block"
	// TargetScopeRange binds the whole range the claim's class holds for the
	// claim's scope: the pool a Block claim of a child class would carve from.
	//
	// This is how a range comes into existence before anything is allocated
	// inside it. Without it the only way to make a range exist is to allocate
	// something underneath it, which forces the caller to invent a scope it
	// does not have yet and leaves a block nothing will ever use.
	//
	// Only a class that names poolPer holds a range — poolPer is what makes a
	// class provision pools at all. A claim naming any other class is refused
	// rather than handed a pool no allocation would ever be served from.
	TargetScopeRange ClaimTarget = "ScopeRange"
)

// +kubebuilder:object:root=true
// +kubebuilder:resource:shortName=ipclaim
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Class",type=string,JSONPath=`.spec.className`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="CIDR",type=string,JSONPath=`.status.allocatedCIDR`
// +kubebuilder:printcolumn:name="Pool",type=string,JSONPath=`.status.poolRef.name`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +genclient

// IPClaim is a long-lived request for an address, bound to one allocation for
// as long as it exists. A claim names a class and carries the scope it was
// made for; it never names a pool, a CIDR, or a region.
//
// Claims are created by the platform on a consumer's behalf, with a
// deterministic name derived from the thing being addressed — which is what
// makes the claim the durable identity a replacement instance finds again.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type IPClaim struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   IPClaimSpec   `json:"spec,omitempty"`
	Status IPClaimStatus `json:"status,omitempty"`
}

type IPClaimSpec struct {
	// ClassName is the class of address being requested. Empty selects the
	// default class for IPFamily, which must then be set.
	// +optional
	ClassName string `json:"className,omitempty"`

	// IPFamily selects the default class when ClassName is empty. It is
	// ignored — and must agree, if set — when ClassName names a class, since a
	// class already fixes its family.
	// +optional
	IPFamily IPFamily `json:"ipFamily,omitempty"`

	// AddressScope is copied from the class on create. It must agree, if set,
	// with the class the claim resolves to. Immutable.
	// +optional
	AddressScope AddressScope `json:"addressScope,omitempty"`

	// Address names the exact block to bind: a bare address (the block of
	// PrefixLength bits starting at it, e.g. "10.0.0.16") or a CIDR (e.g.
	// "10.0.0.16/28", whose length must equal PrefixLength when both are set,
	// and supplies it when PrefixLength is omitted). Omitted, the allocator
	// chooses.
	//
	// The claim is bound to exactly that block or refused: AddressInUse when
	// something holds it, AddressReserved when its pool withholds it,
	// AddressOutsidePool when no pool offering the class contains it, and
	// AddressUnaligned when the address does not start a block of the claim's
	// size. It is never moved to another block or rounded down. Immutable.
	//
	// On a ScopeRange claim it names the range, as a CIDR whose length is the
	// class's pool size (e.g. "fd00:0:a::/48"), and places the class's chain
	// there: each level that exists must contain it, and each missing level is
	// carved at the block of its size containing it. A level already placed
	// elsewhere, including the class's own pool, is AddressOutsidePool naming
	// its range, since a placed pool is never moved; a missing level shared by
	// every consumer of its class is SharedPoolUnplaced. Placing the chain
	// first is how a Block claim adopts an address under a chained class: a
	// Block claim naming an address never has a missing level of its chain
	// provisioned for it, and is refused with RangeUnplaced until the range
	// holding the address has been placed.
	//
	// A refusal describes what holds the address only when it belongs to the
	// claim's own project; another project's block or carve is reported as in
	// use and nothing more.
	// +optional
	Address string `json:"address,omitempty"`

	// PrefixLength is the requested block size in bits. Omitted, the class's
	// DefaultPrefixLength applies. Must fall within the class's
	// AllowedPrefixLengths.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=128
	PrefixLength *int32 `json:"prefixLength,omitempty"`

	// Scope carries the references this claim is made for, keyed by role. The
	// allocator uses them for two things: resolving which pool to draw from,
	// and deciding which allocations this one must not collide with.
	//
	// A claim omitting a role its class names in UniqueWithin, or one its
	// parent chain needs to resolve a pool, is rejected rather than falling
	// back to a wider comparison — a wider comparison would look correct while
	// refusing addresses the narrow one was meant to allow, surfacing as
	// unexplained exhaustion rather than as a missing field.
	//
	// Immutable: a claim whose network or location changed after allocation is
	// incoherent.
	// +optional
	Scope map[string]ScopeRef `json:"scope,omitempty"`

	// Target selects what this claim binds. Empty means Block.
	//
	// Immutable, for the same reason className is: the two targets bind
	// different objects, so changing it would mean releasing one and taking
	// the other under a name whose holder never changed.
	// +optional
	Target ClaimTarget `json:"target,omitempty"`

	// ReclaimPolicy overrides the class default for this claim.
	//
	// Under Retain, deleting the claim leaves its address held. Creating a
	// claim of the same name in the same namespace and project takes that
	// address back, provided it resolves to the same class (the same defining
	// project and name), address family and address scope; its scope projects
	// onto the class's uniqueWithin as before; the pool holding the address is
	// one this claim would be placed in now; and its prefix length and, if it
	// names one, its address agree. A claim that states no prefix length takes
	// the retained one. A claim that differs on any of them is refused with
	// reason RetainedAllocationMismatch naming the field, rather than given a
	// second address. The recreated claim's own reclaim policy applies from
	// then on.
	//
	// Scope references are compared by apiGroup, kind and name, not by object
	// identity: a network deleted and recreated under the same name is the
	// same scope, and a claim naming it reclaims. Until quota counts retained
	// addresses (milo-os/milo#1028), a reclaim is charged as a new claim, so a
	// project at its claim quota cannot reclaim.
	//
	// Retain on a claim whose class defaults to Delete is allowed only under a
	// finite lease: the class's retentionLease, or the maxRetentionLease of the
	// pool the claim lands in (for a reclaim, the pool holding the address).
	// Otherwise the create is refused with 422 and reason
	// RetentionLeaseRequired, naming the class and the pool, because the
	// address would be held indefinitely. A class whose own default is Retain
	// needs no lease. A chained class's pools are provisioned without a cap,
	// so under one the class's retentionLease is what admits the override.
	//
	// The rule is checked when the claim is created. The lease is read again
	// from the class and pool as they are when the claim is deleted, so an
	// edit made in between can still leave the address retained with no lease:
	// the class's retentionLease or the pool's cap removed, the class deleted
	// (a missing class sets no lease), or a class that defaulted to Retain when
	// the claim stated Retain changed to Delete.
	// +optional
	ReclaimPolicy ReclaimPolicy `json:"reclaimPolicy,omitempty"`

	// OwnerRef is the opaque consumer object this claim is made for.
	// +optional
	OwnerRef *ObjectRef `json:"ownerRef,omitempty"`
}

type IPClaimStatus struct {
	// +optional
	Phase ClaimPhase `json:"phase,omitempty"`
	// +optional
	AllocatedCIDR string `json:"allocatedCIDR,omitempty"`
	// Address is the single address form of AllocatedCIDR, set whenever the
	// allocated block holds exactly one address (a /32 or a /128).
	// +optional
	Address string `json:"address,omitempty"`
	// PoolRef names the pool the allocation was drawn from. It is resolved by
	// the allocator, not requested — this is status precisely because the
	// consumer does not choose it.
	// +optional
	PoolRef *LocalRef `json:"poolRef,omitempty"`
	// +optional
	BoundAllocationRef *LocalRef `json:"boundAllocationRef,omitempty"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type IPClaimList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []IPClaim `json:"items"`
}
