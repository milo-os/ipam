package allocation

import (
	"net"
	"testing"
)

// After a NextFit search gives a block, the next search starts at the address
// after the block. After the last block of the range, it starts at the start
// of the range.
func TestAddressAfterABlock(t *testing.T) {
	for _, tc := range []struct {
		name, block, parent, want string
	}{
		{"IPv4, inside the range", "192.0.2.2/32", "192.0.2.0/29", "192.0.2.3"},
		{"IPv4, a block of several addresses", "10.0.0.4/30", "10.0.0.0/24", "10.0.0.8"},
		{"IPv4, at the end of the range", "192.0.2.7/32", "192.0.2.0/29", "192.0.2.0"},
		{"IPv4, at the end of the family", "255.255.255.255/32", "255.255.255.0/24", "255.255.255.0"},
		{"IPv6, inside the range", "2001:db8:0:1000::5/128", "2001:db8:0:1000::/64", "2001:db8:0:1000::6"},
		{"IPv6, at the end of the range", "2001:db8:0:1000:ffff:ffff:ffff:ffff/128", "2001:db8:0:1000::/64", "2001:db8:0:1000::"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := AddressAfter(mustCIDR(t, tc.block), []net.IPNet{mustCIDR(t, tc.parent)})
			if !got.Equal(net.ParseIP(tc.want)) {
				t.Errorf("AddressAfter(%s in %s) = %v, want %s", tc.block, tc.parent, got, tc.want)
			}
		})
	}
}
