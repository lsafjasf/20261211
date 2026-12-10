package boundednested

import (
	"encoding/binary"
	"errors"
	"math"
	"sync"
	"testing"
)

func TestRoundTripNestedArrays(t *testing.T) {
	empty, err := NewLeaf(4, nil)
	if err != nil {
		t.Fatal(err)
	}
	small, err := NewLeaf(1, []uint64{0, 1, 255, 7})
	if err != nil {
		t.Fatal(err)
	}
	wide, err := NewLeaf(8, []uint64{0, 1, math.MaxUint64, 42})
	if err != nil {
		t.Fatal(err)
	}
	root := NewArray(
		NewArray(small, NewArray(wide)),
		empty,
		newLeaf8(t, 9),
	)

	data, err := Encode(root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if !got.IsArray() || got.Count() != 3 {
		t.Fatalf("root = array:%v count:%d", got.IsArray(), got.Count())
	}
	first, ok := got.Child(0)
	if !ok || first.Count() != 2 {
		t.Fatalf("first child = %v, %d", ok, first.Count())
	}
	values, ok := first.Child(0)
	if !ok || values.Width() != 1 || values.Count() != 4 {
		t.Fatalf("values child = %v", ok)
	}
	for i, want := range []uint64{0, 1, 255, 7} {
		value, ok := values.Uint64At(uint64(i))
		if !ok || value != want {
			t.Fatalf("value[%d] = %d, %v; want %d", i, value, ok, want)
		}
	}
	second, ok := first.Child(1)
	if !ok {
		t.Fatal("missing nested wide leaf")
	}
	wideNode, ok := second.Child(0)
	if !ok {
		t.Fatal("missing wide leaf")
	}
	last, ok := wideNode.Uint64At(2)
	if !ok || last != math.MaxUint64 {
		t.Fatalf("wide[2] = %d, %v", last, ok)
	}
}

func TestEveryWidthRoundTrip(t *testing.T) {
	for _, width := range []uint8{1, 2, 4, 8} {
		values := []uint64{0, 1, (1 << (8 * width)) - 1}
		if width == 8 {
			values[2] = math.MaxUint64
		}
		leaf, err := NewLeaf(width, values)
		if err != nil {
			t.Fatalf("width %d: %v", width, err)
		}
		data, err := Encode(leaf)
		if err != nil {
			t.Fatalf("width %d: %v", width, err)
		}
		got, err := Parse(data)
		if err != nil {
			t.Fatalf("width %d: %v", width, err)
		}
		for i, want := range values {
			value, ok := got.Uint64At(uint64(i))
			if !ok || value != want {
				t.Fatalf("width %d value %d = %d, %v; want %d", width, i, value, ok, want)
			}
		}
	}
}

func TestTruncationAtEveryByte(t *testing.T) {
	data, err := Encode(NewArray(
		newLeaf8(t, 1),
		NewArray(newLeaf8(t, 2), newLeaf8(t, 3)),
	))
	if err != nil {
		t.Fatal(err)
	}
	for cut := 0; cut < len(data); cut++ {
		if _, err := Parse(data[:cut]); err == nil {
			t.Fatalf("prefix %d/%d unexpectedly parsed", cut, len(data))
		}
	}
}

func TestDeclaredLeafSpanRejected(t *testing.T) {
	data := append([]byte(Magic), 8)
	data = binary.BigEndian.AppendUint64(data, 1_000_000)
	_, err := Parse(data)
	var classified *Error
	if !errors.As(err, &classified) || classified.Code != CodeDeclaredSize {
		t.Fatalf("error = %#v, want declared_size", err)
	}
}

func TestMultiplicationOverflowRejected(t *testing.T) {
	data := append([]byte(Magic), 8)
	data = binary.BigEndian.AppendUint64(data, math.MaxUint64/2)
	_, err := Parse(data)
	var classified *Error
	if !errors.As(err, &classified) || classified.Code != CodeSizeOverflow {
		t.Fatalf("error = %#v, want size_overflow", err)
	}
}

func TestHugeChildDeclarationIsBounded(t *testing.T) {
	data := append([]byte(Magic), 0)
	data = binary.BigEndian.AppendUint64(data, math.MaxUint64)
	allocs := testing.AllocsPerRun(1000, func() {
		if _, err := Parse(data); err == nil {
			panic("huge child declaration parsed")
		}
	})
	if allocs > 4 {
		t.Fatalf("huge declaration allocated %.1f objects per parse", allocs)
	}
}

func TestChildBudgetRejectedBeforeAllocation(t *testing.T) {
	data, err := Encode(NewArray(NewArray(), NewArray()))
	if err != nil {
		t.Fatal(err)
	}
	limits := DefaultLimits()
	limits.MaxChildren = 1
	_, err = ParseWithLimits(data, limits)
	var classified *Error
	if !errors.As(err, &classified) || classified.Code != CodeChildLimit {
		t.Fatalf("error = %#v, want child_limit", err)
	}
}

func TestEachBudgetIsEnforced(t *testing.T) {
	leafData, err := Encode(newLeaf8(t, 1, 2))
	if err != nil {
		t.Fatal(err)
	}
	arrayData, err := Encode(NewArray(NewArray()))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("input", func(t *testing.T) {
		limits := DefaultLimits()
		limits.MaxInputBytes = uint64(len(leafData) - 1)
		assertCode(t, leafData, limits, CodeInputLimit)
	})
	t.Run("node", func(t *testing.T) {
		limits := DefaultLimits()
		limits.MaxNodes = 1
		assertCode(t, arrayData, limits, CodeNodeLimit)
	})
	t.Run("element", func(t *testing.T) {
		limits := DefaultLimits()
		limits.MaxElements = 1
		assertCode(t, leafData, limits, CodeElementLimit)
	})
	t.Run("memory", func(t *testing.T) {
		limits := DefaultLimits()
		limits.MaxInputBytes = uint64(len(arrayData))
		limits.MaxMemoryBytes = uint64(len(arrayData)) + 8
		assertCode(t, arrayData, limits, CodeMemoryLimit)
	})
	t.Run("custom depth hard cap", func(t *testing.T) {
		limits := DefaultLimits()
		limits.MaxDepth = HardMaxDepth + 1
		assertCode(t, leafData, limits, CodeInvalidLimits)
	})
	t.Run("custom memory hard cap", func(t *testing.T) {
		limits := DefaultLimits()
		limits.MaxInputBytes = HardMemoryLimit
		limits.MaxMemoryBytes = HardMemoryLimit + 1
		assertCode(t, leafData, limits, CodeInvalidLimits)
	})
}

func assertCode(t *testing.T, data []byte, limits Limits, code Code) {
	t.Helper()
	_, err := ParseWithLimits(data, limits)
	var classified *Error
	if !errors.As(err, &classified) || classified.Code != code {
		t.Fatalf("error = %#v, want %s", err, code)
	}
}

func TestDepthLimitRejected(t *testing.T) {
	data := []byte(Magic)
	for i := 0; i < 8; i++ {
		data = append(data, 0)
		data = binary.BigEndian.AppendUint64(data, 1)
	}
	data = append(data, 0)
	data = binary.BigEndian.AppendUint64(data, 0)

	limits := DefaultLimits()
	limits.MaxDepth = 3
	_, err := ParseWithLimits(data, limits)
	var classified *Error
	if !errors.As(err, &classified) || classified.Code != CodeDepthLimit {
		t.Fatalf("error = %#v, want depth_limit", err)
	}
}

func TestSafeAccessorsNeverGoOutOfBounds(t *testing.T) {
	leaf := newLeaf8(t, 10)
	if _, ok := leaf.Uint64At(1); ok {
		t.Fatal("leaf out-of-range access succeeded")
	}
	if _, ok := leaf.Uint64At(math.MaxUint64); ok {
		t.Fatal("leaf max-index access succeeded")
	}
	if _, ok := leaf.Child(0); ok {
		t.Fatal("leaf child access succeeded")
	}
	root := NewArray(leaf)
	if _, ok := root.Child(1); ok {
		t.Fatal("array out-of-range child access succeeded")
	}
	if _, ok := root.Child(math.MaxUint64); ok {
		t.Fatal("array max-index child access succeeded")
	}
	if _, ok := root.Uint64At(0); ok {
		t.Fatal("array value access succeeded")
	}
	var nilNode *Node
	if _, ok := nilNode.Child(0); ok {
		t.Fatal("nil child access succeeded")
	}
	if _, ok := nilNode.Uint64At(0); ok {
		t.Fatal("nil value access succeeded")
	}

	malformed := &Node{width: 8, count: math.MaxUint64, raw: make([]byte, 8)}
	if _, ok := malformed.Uint64At(math.MaxUint64); ok {
		t.Fatal("overflowing value index succeeded")
	}
}

func TestConcurrentParse(t *testing.T) {
	data, err := Encode(NewArray(
		newLeaf8(t, 1, 2, 3),
		NewArray(newLeaf8(t, 4), NewArray(newLeaf8(t, 5))),
	))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for worker := 0; worker < 16; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				root, err := Parse(data)
				if err != nil {
					errs <- err
					return
				}
				if root.Count() != 2 {
					errs <- errors.New("wrong root count")
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestTrailingBytesRejected(t *testing.T) {
	data, err := Encode(newLeaf8(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, 0)
	_, err = Parse(data)
	var classified *Error
	if !errors.As(err, &classified) || classified.Code != CodeTrailingBytes {
		t.Fatalf("error = %#v, want trailing_bytes", err)
	}
}

func TestInvalidHeaderClasses(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		code Code
	}{
		{name: "empty", data: nil, code: CodeTruncated},
		{name: "short magic", data: []byte("BNA"), code: CodeTruncated},
		{name: "bad magic", data: []byte("NOPE"), code: CodeBadMagic},
		{name: "bad width", data: append([]byte(Magic), 3, 0, 0, 0, 0, 0, 0, 0, 0), code: CodeBadWidth},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.data)
			var classified *Error
			if !errors.As(err, &classified) || classified.Code != tc.code {
				t.Fatalf("error = %#v, want %s", err, tc.code)
			}
		})
	}
}

func TestEncodeRejectsNarrowValue(t *testing.T) {
	_, err := NewLeaf(1, []uint64{256})
	var classified *Error
	if !errors.As(err, &classified) || classified.Code != CodeInvalidNode {
		t.Fatalf("error = %#v, want invalid_node", err)
	}
}

type testFataler interface {
	Helper()
	Fatal(args ...any)
}

func newLeaf8(t testFataler, values ...uint64) *Node {
	t.Helper()
	leaf, err := NewLeaf(8, values)
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}
