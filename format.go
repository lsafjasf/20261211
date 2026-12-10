package boundednested

import (
	"encoding/binary"
	"fmt"
)

const (
	// Magic identifies format version 1.
	Magic = "BNA\x01"

	// HardMemoryLimit is the process-wide target from the acceptance contract.
	// DefaultLimits reserves headroom for the Go runtime and caller.
	HardMemoryLimit uint64 = 256 << 20
	// HardMaxDepth prevents a custom configuration from turning a small hostile
	// input into unbounded Go stack growth.
	HardMaxDepth uint32 = 1024

	mib = uint64(1 << 20)

	magicLen    = len(Magic)
	nodeHdrLen  = 9
	nodeMemCost = uint64(64)
	slotMemCost = uint64(8)
)

// Limits are immutable per Parse call. A zero Limits value is invalid; use
// DefaultLimits or fill every field explicitly.
type Limits struct {
	MaxInputBytes  uint64
	MaxMemoryBytes uint64
	MaxDepth       uint32
	MaxNodes       uint64
	MaxChildren    uint64
	MaxElements    uint64
	MaxLeafBytes   uint64
}

// DefaultLimits is conservative enough that the caller's input plus parser
// metadata stays below 256 MiB with runtime headroom.
func DefaultLimits() Limits {
	return Limits{
		MaxInputBytes:  128 * mib,
		MaxMemoryBytes: 224 * mib,
		MaxDepth:       64,
		MaxNodes:       1_000_000,
		MaxChildren:    4_000_000,
		MaxElements:    32_000_000,
		MaxLeafBytes:   128 * mib,
	}
}

func (l Limits) validate() error {
	switch {
	case l.MaxInputBytes == 0:
		return fmt.Errorf("max input bytes must be positive")
	case l.MaxMemoryBytes == 0:
		return fmt.Errorf("max memory bytes must be positive")
	case l.MaxDepth == 0:
		return fmt.Errorf("max depth must be positive")
	case l.MaxDepth > HardMaxDepth:
		return fmt.Errorf("max depth exceeds hard limit %d", HardMaxDepth)
	case l.MaxNodes == 0:
		return fmt.Errorf("max nodes must be positive")
	case l.MaxChildren == 0:
		return fmt.Errorf("max children must be positive")
	case l.MaxElements == 0:
		return fmt.Errorf("max elements must be positive")
	case l.MaxLeafBytes == 0:
		return fmt.Errorf("max leaf bytes must be positive")
	case l.MaxInputBytes > l.MaxMemoryBytes:
		return fmt.Errorf("max input bytes exceeds max memory bytes")
	case l.MaxMemoryBytes > HardMemoryLimit:
		return fmt.Errorf("max memory bytes exceeds hard limit %d", HardMemoryLimit)
	}
	return nil
}

// Node is one parsed array. Leaf nodes keep raw as a view into the input;
// nested nodes own a checked child slice.
type Node struct {
	width    uint8
	count    uint64
	raw      []byte
	children []*Node
}

// Width reports 0 for a nested array and 1, 2, 4, or 8 for a leaf.
func (n *Node) Width() uint8 {
	if n == nil {
		return 0
	}
	return n.width
}

// Count reports the declared and already validated element count.
func (n *Node) Count() uint64 {
	if n == nil {
		return 0
	}
	return n.count
}

// IsLeaf reports whether values are stored in this node.
func (n *Node) IsLeaf() bool {
	return n != nil && n.width != 0
}

// IsArray reports whether this node contains child nodes.
func (n *Node) IsArray() bool {
	return n != nil && n.width == 0
}

// Child returns a nested child. It never panics and returns false for any
// out-of-range, wrong-kind, or nil access.
func (n *Node) Child(index uint64) (*Node, bool) {
	if n == nil || n.width != 0 || index >= n.count ||
		index >= uint64(len(n.children)) {
		return nil, false
	}
	child := n.children[index]
	return child, child != nil
}

// Uint64At returns a leaf value. It never panics and returns false for any
// out-of-range, wrong-kind, or malformed view.
func (n *Node) Uint64At(index uint64) (uint64, bool) {
	if n == nil || n.width == 0 || index >= n.count {
		return 0, false
	}
	width := uint64(n.width)
	rawLen := uint64(len(n.raw))
	if width > rawLen || index > (rawLen-width)/width {
		return 0, false
	}
	start := index * width
	offset := int(start)
	switch n.width {
	case 1:
		return uint64(n.raw[offset]), true
	case 2:
		return uint64(binary.BigEndian.Uint16(n.raw[offset : offset+2])), true
	case 4:
		return uint64(binary.BigEndian.Uint32(n.raw[offset : offset+4])), true
	case 8:
		return binary.BigEndian.Uint64(n.raw[offset : offset+8]), true
	default:
		return 0, false
	}
}

// Code is a stable machine-readable parse failure category.
type Code string

const (
	CodeTruncated     Code = "truncated"
	CodeBadMagic      Code = "bad_magic"
	CodeBadWidth      Code = "bad_width"
	CodeTrailingBytes Code = "trailing_bytes"
	CodeSizeOverflow  Code = "size_overflow"
	CodeDeclaredSize  Code = "declared_size"
	CodeDepthLimit    Code = "depth_limit"
	CodeNodeLimit     Code = "node_limit"
	CodeChildLimit    Code = "child_limit"
	CodeElementLimit  Code = "element_limit"
	CodeInputLimit    Code = "input_limit"
	CodeMemoryLimit   Code = "memory_limit"
	CodeInvalidLimits Code = "invalid_limits"
	CodeInvalidNode   Code = "invalid_node"
)

// Error is a deterministic classification of a rejected input. Offset is the
// absolute byte offset or node-header offset where the violation was found.
type Error struct {
	Code     Code
	Offset   uint64
	Depth    uint32
	Width    uint8
	Declared uint64
	Limit    uint64
	detail   string
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	switch e.Code {
	case CodeTruncated:
		return fmt.Sprintf("boundednested: truncated input at offset %d", e.Offset)
	case CodeBadMagic:
		return fmt.Sprintf("boundednested: bad magic at offset %d", e.Offset)
	case CodeBadWidth:
		return fmt.Sprintf("boundednested: invalid element width %d at offset %d", e.Width, e.Offset)
	case CodeTrailingBytes:
		return fmt.Sprintf("boundednested: trailing bytes at offset %d", e.Offset)
	case CodeSizeOverflow:
		return fmt.Sprintf("boundednested: declared size overflows at offset %d", e.Offset)
	case CodeDeclaredSize:
		return fmt.Sprintf("boundednested: declared size %d exceeds remaining input %d at offset %d", e.Declared, e.Limit, e.Offset)
	case CodeDepthLimit:
		return fmt.Sprintf("boundednested: depth %d exceeds limit %d", e.Depth, e.Limit)
	case CodeNodeLimit:
		return fmt.Sprintf("boundednested: node count exceeds limit %d at offset %d", e.Limit, e.Offset)
	case CodeChildLimit:
		return fmt.Sprintf("boundednested: child count %d exceeds limit %d at offset %d", e.Declared, e.Limit, e.Offset)
	case CodeElementLimit:
		return fmt.Sprintf("boundednested: element count %d exceeds limit %d at offset %d", e.Declared, e.Limit, e.Offset)
	case CodeInputLimit:
		return fmt.Sprintf("boundednested: input size %d exceeds limit %d", e.Declared, e.Limit)
	case CodeMemoryLimit:
		return fmt.Sprintf("boundednested: parser memory %d exceeds limit %d at offset %d", e.Declared, e.Limit, e.Offset)
	case CodeInvalidLimits:
		return fmt.Sprintf("boundednested: %s", e.Detail())
	case CodeInvalidNode:
		return fmt.Sprintf("boundednested: invalid node tree at offset %d: %s", e.Offset, e.Detail())
	default:
		return fmt.Sprintf("boundednested: parse failure %q at offset %d", e.Code, e.Offset)
	}
}

// Detail is reserved for invalid-limit diagnostics. Parse errors never depend
// on it, so the stable fields above remain serializable across versions.
func (e *Error) Detail() string {
	if e == nil || e.detail == "" {
		return "invalid limits"
	}
	return e.detail
}

func (e *Error) setDetail(s string) {
	e.detail = s
}
