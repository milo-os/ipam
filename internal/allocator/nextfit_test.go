package allocator

import (
	"net"
	"testing"
)

// The first NextFit search starts at the higher of the start and the floor. No
// address below the floor is free, so a lower start only pages through held
// blocks.
func TestTheFirstNextFitSearchStartsAtTheHigherOfTheStartAndTheFloor(t *testing.T) {
	floorAt := func(addr string) addressRead {
		return addressRead{found: true, addr: net.ParseIP(addr)}
	}
	for _, tc := range []struct {
		name  string
		start net.IP
		floor addressRead
		want  string
	}{
		{"the floor above the position", net.ParseIP("192.0.2.3"), floorAt("192.0.2.200"), "192.0.2.200"},
		{"the position above the floor", net.ParseIP("192.0.2.200"), floorAt("192.0.2.3"), "192.0.2.200"},
		{"the floor equal to the position", net.ParseIP("192.0.2.3"), floorAt("192.0.2.3"), "192.0.2.3"},
		{"a 4-byte position below a 16-byte floor", net.ParseIP("192.0.2.3").To4(), floorAt("192.0.2.200"), "192.0.2.200"},
		{"IPv6, the floor above the position", net.ParseIP("2001:db8::5"), floorAt("2001:db8::1:0"), "2001:db8::1:0"},
		{"no start, the start of the range", nil, floorAt("192.0.2.200"), "192.0.2.200"},
		{"no floor row", net.ParseIP("192.0.2.3"), addressRead{}, "192.0.2.3"},
		{"a floor that did not parse", net.ParseIP("192.0.2.3"), addressRead{found: true}, "192.0.2.3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := firstSearchStart(tc.start, tc.floor); !got.Equal(net.ParseIP(tc.want)) {
				t.Errorf("firstSearchStart(%v, %v) = %v, want %s", tc.start, tc.floor.addr, got, tc.want)
			}
		})
	}

	if got := firstSearchStart(nil, addressRead{}); got != nil {
		t.Errorf("firstSearchStart(nil, no floor) = %v, want nil, the start of the range", got)
	}
}
