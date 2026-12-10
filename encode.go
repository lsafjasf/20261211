package boundednested

import (
	"encoding/binary"
	"math"
)

// NewLeaf builds a leaf from uint64 values. Values are encoded big-endian at
// the requested width; values that do not fit are rejected.
func NewLeaf(width uint8, values []uint64) (*Node, error) {
	if width != 1 && width != 2 && width != 4 && width != 8 {
		return nil, &Error{Code: CodeBadWidth, Width: width}
	}
	maxInt := int(^uint(0) >> 1)
	if uint64(len(values)) > math.MaxUint64/uint64(width) ||
		len(values) > maxInt/int(width) {
		return nil, &Error{Code: CodeSizeOverflow, Declared: uint64(len(values))}
	}
	if err := validateValues(width, values); err != nil {
		return nil, err
	}
	raw := make([]byte, len(values)*int(width))
	for i, value := range values {
		writeValue(raw[i*int(width):], width, value)
	}
	return &Node{
		width: width,
		count: uint64(len(values)),
		raw:   raw,
	}, nil
}

// NewLeafBytes builds a zero-copy leaf view. The returned node retains payload,
// so the caller must not modify it while the node is in use.
func NewLeafBytes(width uint8, payload []byte) (*Node, error) {
	if width != 1 && width != 2 && width != 4 && width != 8 {
		return nil, &Error{Code: CodeBadWidth, Width: width}
	}
	if len(payload)%int(width) != 0 {
		return nil, &Error{
			Code:     CodeDeclaredSize,
			Declared: uint64(len(payload)),
			Limit:    uint64(len(payload) - len(payload)%int(width)),
		}
	}
	return &Node{
		width: width,
		count: uint64(len(payload) / int(width)),
		raw:   payload,
	}, nil
}

func validateValues(width uint8, values []uint64) error {
	for i, value := range values {
		switch width {
		case 1:
			if value > math.MaxUint8 {
				return &Error{Code: CodeInvalidNode, Offset: uint64(i), detail: "value exceeds 8-bit width"}
			}
		case 2:
			if value > math.MaxUint16 {
				return &Error{Code: CodeInvalidNode, Offset: uint64(i), detail: "value exceeds 16-bit width"}
			}
		case 4:
			if value > math.MaxUint32 {
				return &Error{Code: CodeInvalidNode, Offset: uint64(i), detail: "value exceeds 32-bit width"}
			}
		}
	}
	return nil
}

func writeValue(dst []byte, width uint8, value uint64) {
	switch width {
	case 1:
		dst[0] = byte(value)
	case 2:
		binary.BigEndian.PutUint16(dst[:2], uint16(value))
	case 4:
		binary.BigEndian.PutUint32(dst[:4], uint32(value))
	case 8:
		binary.BigEndian.PutUint64(dst[:8], value)
	}
}

// NewArray copies the child slice so later caller mutations cannot change the
// tree while it is being encoded.
func NewArray(children ...*Node) *Node {
	copied := append([]*Node(nil), children...)
	return &Node{
		width:    0,
		count:    uint64(len(copied)),
		children: copied,
	}
}

// Encode uses DefaultLimits for both validation and the output cap.
func Encode(root *Node) ([]byte, error) {
	return EncodeWithLimits(root, DefaultLimits())
}

// EncodeWithLimits serializes one canonical BNA1 tree after a full preflight.
// No output buffer is allocated until the exact size is known to fit.
func EncodeWithLimits(root *Node, limits Limits) ([]byte, error) {
	if err := limits.validate(); err != nil {
		e := &Error{Code: CodeInvalidLimits}
		e.setDetail(err.Error())
		return nil, e
	}
	size, err := encodedSize(root, limits)
	if err != nil {
		return nil, err
	}
	if size > limits.MaxInputBytes {
		return nil, &Error{
			Code:     CodeInputLimit,
			Declared: size,
			Limit:    limits.MaxInputBytes,
		}
	}
	if size > limits.MaxMemoryBytes {
		return nil, &Error{
			Code:     CodeMemoryLimit,
			Declared: size,
			Limit:    limits.MaxMemoryBytes,
		}
	}

	out := make([]byte, size)
	copy(out, Magic)
	writeNode(out, magicLen, root)
	return out, nil
}

func encodedSize(root *Node, limits Limits) (uint64, error) {
	state := encodeState{limits: limits, size: uint64(magicLen)}
	if err := state.walk(root, 0); err != nil {
		return 0, err
	}
	return state.size, nil
}

type encodeState struct {
	limits    Limits
	size      uint64
	nodes     uint64
	children  uint64
	elements  uint64
	leafBytes uint64
}

func (s *encodeState) walk(n *Node, depth uint32) error {
	if n == nil {
		return &Error{Code: CodeInvalidNode, Depth: depth, detail: "nil node"}
	}
	if depth > s.limits.MaxDepth {
		return &Error{
			Code:  CodeDepthLimit,
			Depth: depth,
			Limit: uint64(s.limits.MaxDepth),
		}
	}
	if s.nodes >= s.limits.MaxNodes {
		return &Error{Code: CodeNodeLimit, Limit: s.limits.MaxNodes}
	}
	s.nodes++
	if !addUint64(&s.size, nodeHdrLen) {
		return &Error{Code: CodeSizeOverflow}
	}

	switch n.width {
	case 0:
		if n.count != uint64(len(n.children)) {
			return &Error{
				Code:     CodeInvalidNode,
				Declared: n.count,
				Limit:    uint64(len(n.children)),
				detail:   "child count mismatch",
			}
		}
		if n.count > s.limits.MaxChildren ||
			s.children > s.limits.MaxChildren-n.count {
			return &Error{
				Code:     CodeChildLimit,
				Declared: n.count,
				Limit:    s.limits.MaxChildren,
			}
		}
		s.children += n.count
		for i, child := range n.children {
			if err := s.walk(child, depth+1); err != nil {
				if e, ok := err.(*Error); ok && e.detail == "nil node" {
					e.Offset = uint64(i)
				}
				return err
			}
		}
		return nil
	case 1, 2, 4, 8:
		if n.count > math.MaxUint64/uint64(n.width) {
			return &Error{Code: CodeSizeOverflow, Declared: n.count, Width: n.width}
		}
		need := n.count * uint64(n.width)
		if need != uint64(len(n.raw)) {
			return &Error{
				Code:     CodeInvalidNode,
				Declared: n.count,
				Limit:    uint64(len(n.raw)),
				Width:    n.width,
				detail:   "leaf payload length mismatch",
			}
		}
		if n.count > s.limits.MaxElements ||
			s.elements > s.limits.MaxElements-n.count ||
			need > s.limits.MaxLeafBytes ||
			s.leafBytes > s.limits.MaxLeafBytes-need {
			return &Error{
				Code:     CodeElementLimit,
				Declared: n.count,
				Limit:    s.limits.MaxElements,
				Width:    n.width,
			}
		}
		s.elements += n.count
		s.leafBytes += need
		if !addUint64(&s.size, need) {
			return &Error{Code: CodeSizeOverflow, Declared: n.count, Width: n.width}
		}
		return nil
	default:
		return &Error{Code: CodeBadWidth, Width: n.width}
	}
}

func writeNode(out []byte, offset int, n *Node) int {
	out[offset] = n.width
	binary.BigEndian.PutUint64(out[offset+1:offset+nodeHdrLen], n.count)
	offset += nodeHdrLen
	if n.width != 0 {
		return offset + copy(out[offset:], n.raw)
	}
	for _, child := range n.children {
		offset = writeNode(out, offset, child)
	}
	return offset
}

func addUint64(value *uint64, delta uint64) bool {
	if *value > math.MaxUint64-delta {
		return false
	}
	*value += delta
	return true
}
