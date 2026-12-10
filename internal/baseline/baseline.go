// Package baseline is a deliberately minimal parser for valid BNA1 inputs.
// It checks spans to avoid panics but has no depth, node, element, or memory
// budgets. It exists only to provide a reproducible performance baseline.
package baseline

import (
	"encoding/binary"
	"errors"
)

var errInvalid = errors.New("baseline: invalid input")

// Node mirrors the public result shape without any budget accounting.
type Node struct {
	Width    uint8
	Count    uint64
	Raw      []byte
	Children []*Node
}

// Parse expects a complete valid BNA1 tree.
func Parse(data []byte) (*Node, error) {
	if len(data) < 4 || string(data[:4]) != "BNA\x01" {
		return nil, errInvalid
	}
	p := parser{data: data, off: 4}
	root, err := p.node()
	if err != nil || p.off != len(data) {
		return nil, errInvalid
	}
	return root, nil
}

type parser struct {
	data []byte
	off  int
}

func (p *parser) node() (*Node, error) {
	if len(p.data)-p.off < 9 {
		return nil, errInvalid
	}
	start := p.off
	width := p.data[start]
	count := binary.BigEndian.Uint64(p.data[start+1 : start+9])
	p.off += 9

	switch width {
	case 1, 2, 4, 8:
		need := count * uint64(width)
		if need > uint64(len(p.data)-p.off) {
			return nil, errInvalid
		}
		end := p.off + int(need)
		n := &Node{Width: width, Count: count, Raw: p.data[p.off:end]}
		p.off = end
		return n, nil
	case 0:
		if count > uint64(len(p.data)-p.off)/9 {
			return nil, errInvalid
		}
		children := make([]*Node, int(count))
		for i := range children {
			child, err := p.node()
			if err != nil {
				return nil, err
			}
			children[i] = child
		}
		return &Node{Count: count, Children: children}, nil
	default:
		return nil, errInvalid
	}
}
