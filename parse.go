package boundednested

import (
	"encoding/binary"
	"math"
)

// Parse uses DefaultLimits.
func Parse(data []byte) (*Node, error) {
	return ParseWithLimits(data, DefaultLimits())
}

// ParseWithLimits validates and decodes exactly one BNA1 tree. Input bytes are
// never copied for leaf values, so the caller must not modify data while the
// returned tree is in use. Any error leaves no usable partial tree.
func ParseWithLimits(data []byte, limits Limits) (*Node, error) {
	if err := limits.validate(); err != nil {
		e := &Error{Code: CodeInvalidLimits}
		e.setDetail(err.Error())
		return nil, e
	}

	inputLen := uint64(len(data))
	if inputLen > limits.MaxInputBytes {
		return nil, &Error{
			Code:     CodeInputLimit,
			Offset:   0,
			Declared: inputLen,
			Limit:    limits.MaxInputBytes,
		}
	}
	if inputLen > limits.MaxMemoryBytes {
		return nil, &Error{
			Code:     CodeMemoryLimit,
			Offset:   0,
			Declared: inputLen,
			Limit:    limits.MaxMemoryBytes,
		}
	}

	p := parser{
		data:   data,
		limits: limits,
		used:   inputLen,
	}
	if uint64(len(data)) < uint64(magicLen) {
		return nil, &Error{Code: CodeTruncated, Offset: 0}
	}
	if string(data[:magicLen]) != Magic {
		return nil, &Error{Code: CodeBadMagic, Offset: 0}
	}
	p.off = magicLen

	root, err := p.node(0)
	if err != nil {
		return nil, err
	}
	if p.off != len(data) {
		return nil, &Error{
			Code:   CodeTrailingBytes,
			Offset: uint64(p.off),
		}
	}
	return root, nil
}

type parser struct {
	data      []byte
	off       int
	limits    Limits
	used      uint64
	nodes     uint64
	children  uint64
	elements  uint64
	leafBytes uint64
}

func (p *parser) node(depth uint32) (*Node, error) {
	if depth > p.limits.MaxDepth {
		return nil, &Error{
			Code:  CodeDepthLimit,
			Depth: depth,
			Limit: uint64(p.limits.MaxDepth),
		}
	}
	if len(p.data)-p.off < nodeHdrLen {
		return nil, &Error{Code: CodeTruncated, Offset: uint64(p.off), Depth: depth}
	}

	start := p.off
	width := p.data[start]
	count := binary.BigEndian.Uint64(p.data[start+1 : start+nodeHdrLen])
	p.off += nodeHdrLen

	if width != 0 && width != 1 && width != 2 && width != 4 && width != 8 {
		return nil, &Error{
			Code:   CodeBadWidth,
			Offset: uint64(start),
			Depth:  depth,
			Width:  width,
		}
	}
	if p.nodes >= p.limits.MaxNodes {
		return nil, &Error{
			Code:   CodeNodeLimit,
			Offset: uint64(start),
			Limit:  p.limits.MaxNodes,
		}
	}
	if nodeMemCost > p.limits.MaxMemoryBytes-p.used {
		return nil, &Error{
			Code:     CodeMemoryLimit,
			Offset:   uint64(start),
			Declared: p.used + nodeMemCost,
			Limit:    p.limits.MaxMemoryBytes,
		}
	}
	p.nodes++
	p.used += nodeMemCost

	if width != 0 {
		if count > math.MaxUint64/uint64(width) {
			return nil, &Error{
				Code:     CodeSizeOverflow,
				Offset:   uint64(start),
				Depth:    depth,
				Width:    width,
				Declared: count,
			}
		}
		need := count * uint64(width)
		if count > p.limits.MaxElements ||
			p.elements > p.limits.MaxElements-count ||
			need > p.limits.MaxLeafBytes ||
			p.leafBytes > p.limits.MaxLeafBytes-need {
			return nil, &Error{
				Code:     CodeElementLimit,
				Offset:   uint64(start),
				Depth:    depth,
				Width:    width,
				Declared: count,
				Limit:    p.limits.MaxElements,
			}
		}
		remaining := uint64(len(p.data) - p.off)
		if need > remaining {
			return nil, &Error{
				Code:     CodeDeclaredSize,
				Offset:   uint64(start),
				Depth:    depth,
				Width:    width,
				Declared: need,
				Limit:    remaining,
			}
		}
		p.elements += count
		p.leafBytes += need
		end := p.off + int(need)
		result := &Node{width: width, count: count, raw: p.data[p.off:end]}
		p.off = end
		return result, nil
	}

	remaining := uint64(len(p.data) - p.off)
	if count > remaining/nodeHdrLen {
		return nil, &Error{
			Code:     CodeDeclaredSize,
			Offset:   uint64(start),
			Depth:    depth,
			Declared: count,
			Limit:    remaining / nodeHdrLen,
		}
	}
	if count > p.limits.MaxChildren ||
		p.children > p.limits.MaxChildren-count {
		return nil, &Error{
			Code:     CodeChildLimit,
			Offset:   uint64(start),
			Depth:    depth,
			Declared: count,
			Limit:    p.limits.MaxChildren,
		}
	}
	slotsCost := count * slotMemCost
	if slotsCost > p.limits.MaxMemoryBytes-p.used {
		return nil, &Error{
			Code:     CodeMemoryLimit,
			Offset:   uint64(start),
			Declared: p.used + slotsCost,
			Limit:    p.limits.MaxMemoryBytes,
		}
	}
	p.children += count
	p.used += slotsCost
	children := make([]*Node, int(count))
	for i := range children {
		child, err := p.node(depth + 1)
		if err != nil {
			return nil, err
		}
		children[i] = child
	}
	return &Node{width: 0, count: count, children: children}, nil
}
