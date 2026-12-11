package ipclaim

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	"go.miloapis.com/ipam/internal/allocator"
	"go.miloapis.com/ipam/internal/tenant"
	"go.miloapis.com/ipam/internal/testdb"
	"go.miloapis.com/ipam/pkg/apis/ipam"
	ipaminstall "go.miloapis.com/ipam/pkg/apis/ipam/install"
	ipamv1alpha1 "go.miloapis.com/ipam/pkg/apis/ipam/v1alpha1"
)

const testProject = "datum-cloud"

// claimCtx is the context a project-scoped caller arrives with.
func claimCtx(project string) context.Context {
	ctx := genericapirequest.WithUser(context.Background(), &user.DefaultInfo{
		Name: "someone",
		Extra: map[string][]string{
			tenant.ExtraParentAPIGroup: {"resourcemanager.miloapis.com"},
			tenant.ExtraParentType:     {"Project"},
			tenant.ExtraParentName:     {project},
		},
	})
	return genericapirequest.WithNamespace(ctx, "default")
}

// newPostgresREST wires the real allocator against a real database, and seeds
// the one class and one pool a claim needs to bind.
func newPostgresREST(t *testing.T) (*AllocatingREST, *pgxpool.Pool) {
	t.Helper()
	db := testdb.Pool(t)
	ctx := context.Background()

	class := &ipamv1alpha1.IPClass{
		TypeMeta:   metav1.TypeMeta{APIVersion: "ipam.miloapis.com/v1alpha1", Kind: "IPClass"},
		ObjectMeta: metav1.ObjectMeta{Name: "standard"},
		Spec: ipamv1alpha1.IPClassSpec{
			IPFamily: ipamv1alpha1.IPv4, DefaultPrefixLength: 24,
		},
	}
	classData, err := json.Marshal(class)
	if err != nil {
		t.Fatalf("marshal class: %v", err)
	}
	if _, err := db.Exec(ctx,
		`INSERT INTO ipam_objects (key, kind, name, data) VALUES ($1,'IPClass',$2,$3)`,
		tenant.Identity{Name: testProject}.ResourceKey("ipclasses", "standard"), "standard", classData); err != nil {
		t.Fatalf("seed class: %v", err)
	}

	pool := &ipamv1alpha1.IPPool{
		TypeMeta:   metav1.TypeMeta{APIVersion: "ipam.miloapis.com/v1alpha1", Kind: "IPPool"},
		ObjectMeta: metav1.ObjectMeta{Name: "us-east"},
		Spec: ipamv1alpha1.IPPoolSpec{
			CIDR: "10.0.0.0/16", IPFamily: ipamv1alpha1.IPv4, ClassNames: []string{"standard"},
		},
		Status: ipamv1alpha1.IPPoolStatus{
			Phase: ipamv1alpha1.PoolReady, AllocatedCIDR: "10.0.0.0/16", IPFamily: ipamv1alpha1.IPv4,
		},
	}
	poolData, err := json.Marshal(pool)
	if err != nil {
		t.Fatalf("marshal pool: %v", err)
	}
	if _, err := db.Exec(ctx,
		`INSERT INTO ipam_objects (key, kind, name, data) VALUES ($1,'IPPool',$2,$3)`,
		tenant.Identity{Name: testProject}.ResourceKey("ippools", "us-east"), "us-east", poolData); err != nil {
		t.Fatalf("seed pool: %v", err)
	}

	scheme := runtime.NewScheme()
	ipaminstall.Install(scheme)
	return &AllocatingREST{
		allocator: allocator.NewPostgresPrefixAllocator(),
		db:        db,
		strategy:  NewStrategy(scheme),
		codec:     serializer.NewCodecFactory(scheme).LegacyCodec(ipamv1alpha1.SchemeGroupVersion),
	}, db
}

// editPool rewrites pool's stored object in the test project directly, as an
// operator's edit would leave it, without the hooks of a pool update.
func editPool(t *testing.T, db *pgxpool.Pool, pool string, edit func(*ipamv1alpha1.IPPool)) {
	t.Helper()
	key, data := editedPool(t, db, pool, edit)
	if _, err := db.Exec(context.Background(), `UPDATE ipam_objects SET data = $2 WHERE key = $1`, key, data); err != nil {
		t.Fatalf("write pool %s: %v", pool, err)
	}
}

// editedPool returns pool's storage key and its stored object after edit, and
// writes nothing, for a caller that writes it in a transaction of its own.
func editedPool(t *testing.T, db *pgxpool.Pool, pool string, edit func(*ipamv1alpha1.IPPool)) (string, []byte) {
	t.Helper()
	key := tenant.Identity{Name: testProject}.ResourceKey("ippools", pool)
	var data []byte
	if err := db.QueryRow(context.Background(), `SELECT data FROM ipam_objects WHERE key = $1`, key).Scan(&data); err != nil {
		t.Fatalf("read pool %s: %v", pool, err)
	}
	var p ipamv1alpha1.IPPool
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatalf("decode pool %s: %v", pool, err)
	}
	edit(&p)
	data, err := json.Marshal(&p)
	if err != nil {
		t.Fatalf("encode pool %s: %v", pool, err)
	}
	return key, data
}

func newClassClaim() *ipam.IPClaim {
	return &ipam.IPClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "claim-1", Namespace: "default"},
		Spec:       ipam.IPClaimSpec{ClassName: "standard", IPFamily: ipam.IPv4},
	}
}

func countRows(t *testing.T, db *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// A claim names a class and comes back bound to the pool the allocator chose.
func TestCreateBindsAClaimThroughItsClass(t *testing.T) {
	r, _ := newPostgresREST(t)

	obj, err := r.Create(claimCtx(testProject), newClassClaim(), nil, &metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	claim := obj.(*ipam.IPClaim)

	if claim.Status.Phase != ipam.ClaimBound {
		t.Errorf("phase = %q, want %q", claim.Status.Phase, ipam.ClaimBound)
	}
	if claim.Status.AllocatedCIDR != "10.0.0.0/24" {
		t.Errorf("allocatedCIDR = %q, want the first /24 of the pool", claim.Status.AllocatedCIDR)
	}
	// The pool is resolved, not requested, so the claim reports it on status.
	if claim.Status.PoolRef == nil || claim.Status.PoolRef.Name != "us-east" {
		t.Errorf("status.poolRef = %v, want us-east", claim.Status.PoolRef)
	}
}

// The IPAllocation a claim materialises never passes through a create handler
// of its own, so nothing else would stamp the metadata every stored object is
// expected to carry.
func TestCreateStampsSystemFieldsOnTheAllocation(t *testing.T) {
	r, db := newPostgresREST(t)

	if _, err := r.Create(claimCtx(testProject), newClassClaim(), nil, &metav1.CreateOptions{}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	var creationTimestamp, uid string
	if err := db.QueryRow(context.Background(),
		`SELECT ipam_data_to_jsonb(data) -> 'metadata' ->> 'creationTimestamp',
		        ipam_data_to_jsonb(data) -> 'metadata' ->> 'uid'
		   FROM ipam_objects WHERE kind = 'IPAllocation'`,
	).Scan(&creationTimestamp, &uid); err != nil {
		t.Fatalf("read allocation metadata: %v", err)
	}
	if creationTimestamp == "" {
		t.Error("allocation has no creationTimestamp")
	}
	if uid == "" {
		t.Error("allocation has no uid")
	}
}

// Server dry-run computes the real next CIDR and persists none of it.
func TestCreateDryRunPersistsNothing(t *testing.T) {
	r, db := newPostgresREST(t)
	ctx := claimCtx(testProject)

	obj, err := r.Create(ctx, newClassClaim(), nil, &metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got := obj.(*ipam.IPClaim).Status.AllocatedCIDR; got != "10.0.0.0/24" {
		t.Errorf("dry run returned %q, want the CIDR a real create would take", got)
	}

	if n := countRows(t, db, `SELECT count(*) FROM ipam_cidr_allocations`); n != 0 {
		t.Errorf("dry run left %d allocation rows, want 0", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM ipam_objects WHERE kind = 'IPClaim'`); n != 0 {
		t.Errorf("dry run left %d claim rows, want 0", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM ipam_objects WHERE kind = 'IPAllocation'`); n != 0 {
		t.Errorf("dry run left %d allocation objects, want 0", n)
	}

	// The capacity it did not consume is still there for a real claim.
	obj, err = r.Create(ctx, newClassClaim(), nil, &metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Create after dry run: %v", err)
	}
	if got := obj.(*ipam.IPClaim).Status.AllocatedCIDR; got != "10.0.0.0/24" {
		t.Errorf("after dry run, real create took %q; the dry run consumed capacity", got)
	}
}

// Every key a claim writes carries the caller's project prefix.
func TestCreateWritesOnlyIntoTheCallersProject(t *testing.T) {
	r, db := newPostgresREST(t)

	if _, err := r.Create(claimCtx(testProject), newClassClaim(), nil, &metav1.CreateOptions{}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	rows, err := db.Query(context.Background(),
		`SELECT key FROM ipam_objects WHERE kind IN ('IPClaim','IPAllocation') ORDER BY key`)
	if err != nil {
		t.Fatalf("list keys: %v", err)
	}
	defer rows.Close()

	prefix := "project/" + testProject + "/ipam.miloapis.com/"
	var seen int
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("scan key: %v", err)
		}
		seen++
		if !strings.HasPrefix(key, prefix) {
			t.Errorf("wrote %q, which is outside %q", key, prefix)
		}
	}
	if seen != 2 {
		t.Errorf("wrote %d objects, want the claim and its allocation", seen)
	}
}

// A caller with no project resolves no class, rather than reaching an
// unprefixed keyspace.
func TestCreateRefusesACallerWithNoProject(t *testing.T) {
	r, _ := newPostgresREST(t)
	ctx := genericapirequest.WithNamespace(context.Background(), "default")

	if _, err := r.Create(ctx, newClassClaim(), nil, &metav1.CreateOptions{}); err == nil {
		t.Fatal("Create succeeded for a caller carrying no project")
	}
}

// Creating the same claim name twice is a name collision, not a service
// fault: the second create is refused with a 409 that names the claim and
// carries no schema detail, so a controller creating by a stable name can
// recognise it.
func TestCreatingTheSameClaimNameTwiceConflicts(t *testing.T) {
	r, _ := newPostgresREST(t)
	ctx := claimCtx(testProject)

	if _, err := r.Create(ctx, newClassClaim(), nil, &metav1.CreateOptions{}); err != nil {
		t.Fatalf("first Create: %v", err)
	}

	_, err := r.Create(ctx, newClassClaim(), nil, &metav1.CreateOptions{})
	if err == nil {
		t.Fatal("second Create succeeded; a duplicate claim name must be refused")
	}
	var statusErr *apierrors.StatusError
	if errors.As(err, &statusErr) {
		t.Logf("second create: code=%d message=%s", statusErr.ErrStatus.Code, statusErr.ErrStatus.Message)
	} else {
		t.Logf("second create: %T %v", err, err)
	}
	if !apierrors.IsConflict(err) {
		t.Errorf("Create returned %v (%T), want a 409 Conflict", err, err)
	}
	for _, leak := range []string{"ipam_cidr_allocations", "ipam_objects", "constraint", "SQLSTATE", "23505"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("conflict message leaks schema detail %q: %v", leak, err)
		}
	}
	if !strings.Contains(err.Error(), "claim-1") {
		t.Errorf("conflict message does not name the claim: %v", err)
	}
}

// markClassDefault annotates the seeded class as the default for its family, so
// a claim naming only a family resolves to it.
func markClassDefault(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	key := tenant.Identity{Name: testProject}.ResourceKey("ipclasses", "standard")
	if _, err := db.Exec(context.Background(),
		`UPDATE ipam_objects
		    SET data = convert_to(jsonb_set(ipam_data_to_jsonb(data), '{metadata,annotations}', $2::jsonb)::text, 'UTF8')
		  WHERE key = $1`,
		key, `{"`+ipamv1alpha1.IsDefaultClassAnnotation+`":"true"}`); err != nil {
		t.Fatalf("mark class default: %v", err)
	}
}

// A claim that names only a family is resolved against the default class, and
// the class it resolved to is written into the claim. Leaving it implicit meant
// the object never recorded what it allocated under: the default for a family
// can be repointed, so the answer is not recoverable afterwards.
func TestCreateDefaultsTheResolvedClassIntoSpec(t *testing.T) {
	r, db := newPostgresREST(t)
	markClassDefault(t, db)

	claim := &ipam.IPClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "family-only", Namespace: "default"},
		Spec:       ipam.IPClaimSpec{IPFamily: ipam.IPv4},
	}
	obj, err := r.Create(claimCtx(testProject), claim, nil, &metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got := obj.(*ipam.IPClaim).Spec.ClassName; got != "standard" {
		t.Errorf("returned spec.className = %q, want the class it resolved to", got)
	}

	var stored string
	if err := db.QueryRow(context.Background(),
		`SELECT ipam_data_to_jsonb(data)->'spec'->>'className' FROM ipam_objects
		  WHERE kind='IPClaim' AND name='family-only'`).Scan(&stored); err != nil {
		t.Fatalf("read stored claim: %v", err)
	}
	if stored != "standard" {
		t.Errorf("stored spec.className = %q, want standard: the choice must outlive the request", stored)
	}
}

// A claim may state a family as a selector, but not as a second opinion about a
// class it names. This used to be ignored: the claim asked for IPv4, the IPv6
// class answered, and nothing said so.
func TestCreateRefusesAFamilyTheClassDoesNotHandOut(t *testing.T) {
	r, _ := newPostgresREST(t)

	claim := &ipam.IPClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "mismatched", Namespace: "default"},
		Spec:       ipam.IPClaimSpec{ClassName: "standard", IPFamily: ipam.IPv6},
	}
	_, err := r.Create(claimCtx(testProject), claim, nil, &metav1.CreateOptions{})
	if err == nil {
		t.Fatal("Create succeeded; a claim asking for IPv6 from an IPv4 class must be refused")
	}
	if !apierrors.IsBadRequest(err) {
		t.Errorf("error = %v, want a bad request", err)
	}
	if !strings.Contains(err.Error(), "IPv6") || !strings.Contains(err.Error(), "standard") {
		t.Errorf("error %q should name both the family asked for and the class", err)
	}
}

// Agreeing is fine, and has to stay fine: the fabric-identity controller sets
// both fields on every claim it files.
func TestCreateAcceptsAFamilyThatAgreesWithTheClass(t *testing.T) {
	r, _ := newPostgresREST(t)

	claim := &ipam.IPClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "agreeing", Namespace: "default"},
		Spec:       ipam.IPClaimSpec{ClassName: "standard", IPFamily: ipam.IPv4},
	}
	if _, err := r.Create(claimCtx(testProject), claim, nil, &metav1.CreateOptions{}); err != nil {
		t.Fatalf("Create: %v", err)
	}
}

// seedReference adds a class named name to project that points at the seeded
// "standard" definition in testProject, optionally as the project's default.
func seedReference(t *testing.T, db *pgxpool.Pool, project, name string, isDefault bool) {
	t.Helper()
	class := &ipamv1alpha1.IPClass{
		TypeMeta:   metav1.TypeMeta{APIVersion: "ipam.miloapis.com/v1alpha1", Kind: "IPClass"},
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: ipamv1alpha1.IPClassSpec{
			Source: &ipamv1alpha1.ClassSourceRef{Project: testProject, Name: "standard"},
		},
	}
	if isDefault {
		class.Annotations = map[string]string{ipamv1alpha1.IsDefaultClassAnnotation: "true"}
	}
	data, err := json.Marshal(class)
	if err != nil {
		t.Fatalf("marshal reference: %v", err)
	}
	if _, err := db.Exec(context.Background(),
		`INSERT INTO ipam_objects (key, kind, name, data) VALUES ($1,'IPClass',$2,$3)`,
		tenant.Identity{Name: project}.ResourceKey("ipclasses", name), name, data); err != nil {
		t.Fatalf("seed reference in %s: %v", project, err)
	}
}

func storedClassName(t *testing.T, db *pgxpool.Pool, claim string) string {
	t.Helper()
	var stored string
	if err := db.QueryRow(context.Background(),
		`SELECT ipam_data_to_jsonb(data)->'spec'->>'className' FROM ipam_objects
		  WHERE kind='IPClaim' AND name=$1`, claim).Scan(&stored); err != nil {
		t.Fatalf("read stored claim: %v", err)
	}
	return stored
}

// A claim that reaches a class through a reference keeps the reference's name.
// The definition's name belongs to the source project: in the claim's own
// project it names nothing, or another class, and spec.className is immutable.
func TestCreateKeepsTheReferenceNameAClaimNamed(t *testing.T) {
	r, db := newPostgresREST(t)
	const consumer = "consumer-project"
	seedReference(t, db, consumer, "shared", false)

	claim := &ipam.IPClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "through-reference", Namespace: "default"},
		Spec:       ipam.IPClaimSpec{ClassName: "shared"},
	}
	obj, err := r.Create(claimCtx(consumer), claim, nil, &metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got := obj.(*ipam.IPClaim).Spec.ClassName; got != "shared" {
		t.Errorf("returned spec.className = %q, want shared", got)
	}
	if got := storedClassName(t, db, "through-reference"); got != "shared" {
		t.Errorf("stored spec.className = %q, want shared", got)
	}
}

// The same when the reference is the consumer project's default for the family.
func TestCreateDefaultsTheReferenceNameIntoSpec(t *testing.T) {
	r, db := newPostgresREST(t)
	const consumer = "consumer-project"
	seedReference(t, db, consumer, "shared", true)

	claim := &ipam.IPClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "default-reference", Namespace: "default"},
		Spec:       ipam.IPClaimSpec{IPFamily: ipam.IPv4},
	}
	obj, err := r.Create(claimCtx(consumer), claim, nil, &metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got := obj.(*ipam.IPClaim).Spec.ClassName; got != "shared" {
		t.Errorf("returned spec.className = %q, want shared", got)
	}
	if got := storedClassName(t, db, "default-reference"); got != "shared" {
		t.Errorf("stored spec.className = %q, want shared", got)
	}
}

func TestCreateFillsTheClassAndFamilyBeforeAdmission(t *testing.T) {
	r, _ := newPostgresREST(t)
	claim := newClassClaim()
	claim.Spec.IPFamily = ""

	var admitted ipam.IPClaimSpec
	validate := func(_ context.Context, obj runtime.Object) error {
		admitted = obj.(*ipam.IPClaim).Spec
		return nil
	}

	obj, err := r.Create(claimCtx(testProject), claim, validate, &metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if admitted.IPFamily != ipam.IPv4 || admitted.ClassName != "standard" {
		t.Errorf("admission saw className %q ipFamily %q, want standard and IPv4", admitted.ClassName, admitted.IPFamily)
	}
	if got := obj.(*ipam.IPClaim).Spec.IPFamily; got != ipam.IPv4 {
		t.Errorf("stored ipFamily = %q, want %q", got, ipam.IPv4)
	}
}

func TestCreateRefusesAFamilyMismatchBeforeAdmission(t *testing.T) {
	r, db := newPostgresREST(t)
	claim := newClassClaim()
	claim.Spec.IPFamily = ipam.IPv6

	admitted := false
	validate := func(context.Context, runtime.Object) error {
		admitted = true
		return nil
	}

	_, err := r.Create(claimCtx(testProject), claim, validate, &metav1.CreateOptions{})
	if !apierrors.IsBadRequest(err) {
		t.Fatalf("Create returned %v, want a bad request", err)
	}
	if admitted {
		t.Error("a mismatched claim reached admission")
	}
	if n := countRows(t, db, `SELECT count(*) FROM ipam_objects WHERE kind = 'IPClaim'`); n != 0 {
		t.Errorf("refused claim left %d rows, want 0", n)
	}
}

func markStandardClassScope(t *testing.T, db *pgxpool.Pool, s ipamv1alpha1.AddressScope) {
	t.Helper()
	class := &ipamv1alpha1.IPClass{
		TypeMeta:   metav1.TypeMeta{APIVersion: "ipam.miloapis.com/v1alpha1", Kind: "IPClass"},
		ObjectMeta: metav1.ObjectMeta{Name: "standard"},
		Spec: ipamv1alpha1.IPClassSpec{
			IPFamily: ipamv1alpha1.IPv4, AddressScope: s, DefaultPrefixLength: 24,
		},
	}
	data, err := json.Marshal(class)
	if err != nil {
		t.Fatalf("marshal class: %v", err)
	}
	if _, err := db.Exec(context.Background(),
		`UPDATE ipam_objects SET data = $2 WHERE key = $1`,
		tenant.Identity{Name: testProject}.ResourceKey("ipclasses", "standard"), data); err != nil {
		t.Fatalf("update class: %v", err)
	}
}

func TestCreateCopiesTheAddressScopeFromTheClassBeforeAdmission(t *testing.T) {
	r, db := newPostgresREST(t)
	markStandardClassScope(t, db, ipamv1alpha1.AddressScopePublic)
	claim := newClassClaim()
	claim.Spec.IPFamily = ""

	var admitted ipam.AddressScope
	validate := func(_ context.Context, obj runtime.Object) error {
		admitted = obj.(*ipam.IPClaim).Spec.AddressScope
		return nil
	}

	obj, err := r.Create(claimCtx(testProject), claim, validate, &metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if admitted != ipam.AddressScopePublic {
		t.Errorf("admission saw addressScope %q, want %q", admitted, ipam.AddressScopePublic)
	}
	if got := obj.(*ipam.IPClaim).Spec.AddressScope; got != ipam.AddressScopePublic {
		t.Errorf("stored addressScope = %q, want %q", got, ipam.AddressScopePublic)
	}
}

func TestCreateRefusesAnAddressScopeThatContradictsTheClass(t *testing.T) {
	r, db := newPostgresREST(t)
	markStandardClassScope(t, db, ipamv1alpha1.AddressScopePrivate)
	claim := newClassClaim()
	claim.Spec.AddressScope = ipam.AddressScopePublic

	admitted := false
	validate := func(context.Context, runtime.Object) error {
		admitted = true
		return nil
	}

	_, err := r.Create(claimCtx(testProject), claim, validate, &metav1.CreateOptions{})
	if !apierrors.IsBadRequest(err) {
		t.Fatalf("Create returned %v, want a bad request", err)
	}
	if !strings.Contains(err.Error(), "Public") || !strings.Contains(err.Error(), "standard") {
		t.Errorf("error %q should name both the scope asked for and the class", err)
	}
	if admitted {
		t.Error("a contradicted claim reached admission")
	}
	if n := countRows(t, db, `SELECT count(*) FROM ipam_objects WHERE kind = 'IPClaim'`); n != 0 {
		t.Errorf("refused claim left %d rows, want 0", n)
	}
}

func TestCreateLeavesTheAddressScopeEmptyWhenTheClassStatesNone(t *testing.T) {
	r, _ := newPostgresREST(t)

	var admitted ipam.AddressScope = "unset"
	validate := func(_ context.Context, obj runtime.Object) error {
		admitted = obj.(*ipam.IPClaim).Spec.AddressScope
		return nil
	}

	obj, err := r.Create(claimCtx(testProject), newClassClaim(), validate, &metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if admitted != "" {
		t.Errorf("admission saw addressScope %q, want empty", admitted)
	}
	if got := obj.(*ipam.IPClaim).Spec.AddressScope; got != "" {
		t.Errorf("stored addressScope = %q, want empty", got)
	}
}
