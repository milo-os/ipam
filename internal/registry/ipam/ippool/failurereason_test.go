package ippool

import (
	"errors"
	"fmt"
	"testing"

	"go.miloapis.com/ipam/internal/allocator"
	"go.miloapis.com/ipam/internal/tracing"
)

// errOutsideLimits is the allocator's refusal of a /25 from the pool "parent",
// whose maxPrefixLength is 24.
var errOutsideLimits = fmt.Errorf("%w: /25 is greater than maxPrefixLength 24 of pool %q",
	allocator.ErrPrefixLengthOutsideLimits, "parent")

// A child pool whose carve fails is traced by the cause. A refusal the caller
// has to fix, such as a length the parent's limits do not allow, is not a
// server fault.
func TestAChildPoolsCarveFailureIsTracedByItsCause(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"parent exhausted", allocator.ErrPoolExhausted, tracing.ReasonExhausted},
		{"parent not found", allocator.ErrPoolNotFound, tracing.ReasonPoolNotFound},
		{"outside the parent's limits", errOutsideLimits, tracing.ReasonInvalid},
		{"database", errors.New("conn closed"), tracing.ReasonTxError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := carveSpanReason(tc.err); got != tc.want {
				t.Errorf("carveSpanReason(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

// A stranded child pool's Allocated condition says what in its parent refused
// the carve, and for a limit it gives the allocator's message, which names the
// limit. Any other failure is the server's, and sets no condition.
func TestAStrandedChildPoolsConditionNamesTheParentsRefusal(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		wantReason  string
		wantMessage string
	}{
		{"parent exhausted", allocator.ErrPoolExhausted, "ParentExhausted", `parent IPPool "parent" has no free /25`},
		{"outside the parent's limits", errOutsideLimits, "PrefixLengthRejected", errOutsideLimits.Error()},
		{"parent not found", allocator.ErrPoolNotFound, "ParentNotFound", `parent IPPool "parent" not found`},
		{"database", errors.New("conn closed"), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, message, ok := carveRefusal(tc.err, "parent", 25)
			if ok != (tc.wantReason != "") || reason != tc.wantReason || message != tc.wantMessage {
				t.Errorf("carveRefusal(%v) = %q, %q, %v; want %q, %q", tc.err, reason, message, ok, tc.wantReason, tc.wantMessage)
			}
		})
	}
}
