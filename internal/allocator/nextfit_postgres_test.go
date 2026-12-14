package allocator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"go.miloapis.com/ipam/internal/tenant"
	"go.miloapis.com/ipam/internal/testdb"
	ipamv1alpha1 "go.miloapis.com/ipam/pkg/apis/ipam/v1alpha1"
)

// nextFitPool is a NextFit pool of one block size, as validation requires.
type nextFitPool struct {
	key       string
	prefixLen int
	family    ipamv1alpha1.IPFamily
}

// seedNextFitPool seeds a NextFit pool whose minPrefixLength and
// maxPrefixLength are both prefixLen. reservations may be nil.
func seedNextFitPool(t *testing.T, db *pgxpool.Pool, name, cidr string, prefixLen int, reservations *ipamv1alpha1.ReservationSpec) nextFitPool {
	t.Helper()
	family := ipamv1alpha1.IPv4
	if strings.Contains(cidr, ":") {
		family = ipamv1alpha1.IPv6
	}
	obj := &ipamv1alpha1.IPPool{
		TypeMeta:   metav1.TypeMeta{APIVersion: "ipam.miloapis.com/v1alpha1", Kind: "IPPool"},
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: ipamv1alpha1.IPPoolSpec{
			CIDR: cidr, IPFamily: family,
			Allocation: ipamv1alpha1.AllocationSpec{
				MinPrefixLength: prefixLen, MaxPrefixLength: prefixLen,
				Strategy: ipamv1alpha1.NextFit,
			},
			Reservations: reservations,
		},
		Status: ipamv1alpha1.IPPoolStatus{
			Phase: ipamv1alpha1.PoolReady, AllocatedCIDR: cidr, IPFamily: family,
		},
	}
	data, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal pool: %v", err)
	}
	key := tenant.Identity{Name: testProject}.ResourceKey("ippools", name)
	if _, err := db.Exec(context.Background(),
		`INSERT INTO ipam_objects (key, kind, name, data) VALUES ($1,'IPPool',$2,$3)`,
		key, name, data); err != nil {
		t.Fatalf("seed pool: %v", err)
	}
	return nextFitPool{key: key, prefixLen: prefixLen, family: family}
}

// claim allocates one block of the pool's size and commits it. It returns ""
// when the pool is exhausted.
func (p nextFitPool) claim(t *testing.T, db *pgxpool.Pool, claim string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	cidr, err := NewPostgresPrefixAllocator().AllocatePrefix(ctx, tx, PrefixRequest{
		PoolKey: p.key, PrefixLen: p.prefixLen, IPFamily: string(p.family),
		ClaimKey: claim, AllocationKey: claim, OwnerProject: testProject,
	})
	if err != nil {
		_ = tx.Rollback(ctx)
		if errors.Is(err, ErrPoolExhausted) {
			return ""
		}
		t.Fatalf("allocate %s: %v", claim, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return cidr
}

// The reproduction of milo-os/ipam#241, on a NextFit pool. FirstFit gives the
// fourth claim the freed 192.0.2.1/32.
func TestANextFitPoolGivesTheFreedAddressLast(t *testing.T) {
	db := testdb.Pool(t)
	pool := seedNextFitPool(t, db, "nextfit-repro", "192.0.2.0/29", 32, nil)
	for _, c := range []string{"claim-a", "claim-b", "claim-c"} {
		pool.claim(t, db, c)
	}
	release(t, db, "claim-b")

	if got := pool.claim(t, db, "claim-d"); got != "192.0.2.3/32" {
		t.Errorf("claim-d got %s, want 192.0.2.3/32, the address after the last one given", got)
	}
}
