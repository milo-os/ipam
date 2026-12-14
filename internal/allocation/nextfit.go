package allocation

import (
	"math/big"
	"net"
)

// AddressAfter returns where a NextFit search starts after it gave block: the
// address after block. After the last block of the range, the order wraps, so
// it returns the start of the range.
//
// The range is parents, in the order a Scan walks them. It returns nil when
// parents is empty, which a Scan reads as the start of the range.
func AddressAfter(block net.IPNet, parents []net.IPNet) net.IP {
	if len(parents) == 0 {
		return nil
	}
	_, bits := block.Mask.Size()
	_, end := cidrBounds(block)
	_, last := cidrBounds(parents[len(parents)-1])
	next := new(big.Int).Add(end, big.NewInt(1))
	if end.Cmp(last) == 0 || next.BitLen() > bits {
		_, startBits := parents[0].Mask.Size()
		return intToIP(cidrFirstAddr(parents[0]), startBits)
	}
	return intToIP(next, bits)
}
