// Package corpus builds deterministic legal BNA1 trees for tests, benchmarks,
// and the acceptance report.
package corpus

import (
	"math/rand"

	"boundednested"
)

var widths = [...]uint8{1, 2, 4, 8}

// Legal returns one legal tree. Depth is capped so encoding is accepted by the
// default 64-level limit.
func Legal(r *rand.Rand) (*boundednested.Node, error) {
	return node(r, 0)
}

func node(r *rand.Rand, depth int) (*boundednested.Node, error) {
	if depth >= 5 || r.Intn(3) == 0 {
		width := widths[r.Intn(len(widths))]
		count := r.Intn(12)
		values := make([]uint64, count)
		for i := range values {
			values[i] = randomValue(r, width)
		}
		return boundednested.NewLeaf(width, values)
	}
	count := r.Intn(5)
	children := make([]*boundednested.Node, count)
	for i := range children {
		child, err := node(r, depth+1)
		if err != nil {
			return nil, err
		}
		children[i] = child
	}
	return boundednested.NewArray(children...), nil
}

func randomValue(r *rand.Rand, width uint8) uint64 {
	value := r.Uint64()
	switch width {
	case 1:
		return value & 0xff
	case 2:
		return value & 0xffff
	case 4:
		return value & 0xffffffff
	default:
		return value
	}
}

// Checksum folds every leaf value into a deterministic 64-bit value. The bool
// is false if any accessor rejects an index that the parser declared valid.
func Checksum(n *boundednested.Node) (uint64, bool) {
	if n == nil {
		return 0, false
	}
	var sum uint64 = 0x9e3779b97f4a7c15
	if n.IsArray() {
		for i := uint64(0); i < n.Count(); i++ {
			child, ok := n.Child(i)
			if !ok {
				return 0, false
			}
			sub, ok := Checksum(child)
			if !ok {
				return 0, false
			}
			sum ^= sub + 0x9e3779b97f4a7c15 + (sum << 6) + (sum >> 2)
		}
		return sum, true
	}
	for i := uint64(0); i < n.Count(); i++ {
		value, ok := n.Uint64At(i)
		if !ok {
			return 0, false
		}
		sum ^= value + 0x9e3779b97f4a7c15 + (sum << 6) + (sum >> 2)
	}
	return sum, true
}

// Counts returns nodes, child slots, elements, and maximum depth.
func Counts(n *boundednested.Node) (nodes, children, elements uint64, depth int, ok bool) {
	if n == nil {
		return 0, 0, 0, 0, false
	}
	nodes = 1
	if n.IsArray() {
		children = n.Count()
		for i := uint64(0); i < n.Count(); i++ {
			child, found := n.Child(i)
			if !found {
				return 0, 0, 0, 0, false
			}
			cn, cc, ce, cd, cok := Counts(child)
			if !cok {
				return 0, 0, 0, 0, false
			}
			nodes += cn
			children += cc
			elements += ce
			if cd+1 > depth {
				depth = cd + 1
			}
		}
		return nodes, children, elements, depth, true
	}
	return nodes, 0, n.Count(), 0, true
}
