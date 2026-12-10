package mixedkeys

import (
	"bytes"
	"math/rand"
	"slices"
	"testing"
)

func TestSortMatchesReferenceAcrossVersions(t *testing.T) {
	legacy := MustCodec(ModeLegacy)
	consistent := MustCodec(ModeConsistent)
	keys := sampleKeys()
	encoded := make([][]byte, 0, len(keys)*2)
	for i, key := range keys {
		codec := consistent
		if i%2 == 0 {
			codec = legacy
		}
		encoded = append(encoded, mustEncode(t, legacy, key))
		encoded = append(encoded, mustEncode(t, codec, key))
	}
	sorted, err := Sort(encoded)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(sorted); i++ {
		previous, err := Decode(sorted[i-1])
		if err != nil {
			t.Fatal(err)
		}
		current, err := Decode(sorted[i])
		if err != nil {
			t.Fatal(err)
		}
		if referenceCompare(previous, current) > 0 {
			t.Fatalf("sort inversion at %d: %+v > %+v", i, previous, current)
		}
	}
}

func TestSortStableForEqualKeys(t *testing.T) {
	legacy := MustCodec(ModeLegacy)
	consistent := MustCodec(ModeConsistent)
	keys := [][]byte{
		mustEncode(t, consistent, IntKey(7)),
		mustEncode(t, legacy, StringKey("x")),
		mustEncode(t, legacy, IntKey(7)),
		mustEncode(t, consistent, StringKey("x")),
	}
	sorted, err := Sort(keys)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(sorted[0], keys[0]) || !bytes.Equal(sorted[1], keys[2]) {
		t.Fatal("equal int keys did not retain input order")
	}
	if !bytes.Equal(sorted[2], keys[1]) || !bytes.Equal(sorted[3], keys[3]) {
		t.Fatal("equal string keys did not retain input order")
	}
}

func TestGroupingAcrossVersionsIsExact(t *testing.T) {
	legacy := MustCodec(ModeLegacy)
	consistent := MustCodec(ModeConsistent)
	values := []Key{
		NullKey(), BoolKey(false), BoolKey(true),
		IntKey(-3), IntKey(0), IntKey(9),
		UintKey(1), UintKey(1<<63 + 1),
		FloatKey(-1.5), FloatKey(0), FloatKey(2.25),
		StringKey(""), StringKey("same"), StringKey("same\x00"),
		BytesKey([]byte{0}), BytesKey([]byte{0, 0}),
	}
	inputs := make([][]byte, 0, len(values)*4)
	for _, key := range values {
		inputs = append(inputs,
			mustEncode(t, legacy, key),
			mustEncode(t, consistent, key),
			mustEncode(t, legacy, key),
			mustEncode(t, consistent, key),
		)
	}
	rand.New(rand.NewSource(20261211)).Shuffle(len(inputs), func(i, j int) {
		inputs[i], inputs[j] = inputs[j], inputs[i]
	})

	result, err := BuildGroups(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Groups) != len(values) {
		t.Fatalf("groups=%d want=%d", len(result.Groups), len(values))
	}
	seen := make([]bool, len(inputs))
	for groupIndex, group := range result.Groups {
		if len(group.Keys) != 4 {
			t.Fatalf("group %d has %d keys want 4", groupIndex, len(group.Keys))
		}
		for _, raw := range group.Keys {
			found := false
			for inputIndex, input := range inputs {
				if !seen[inputIndex] && bytes.Equal(raw, input) {
					seen[inputIndex] = true
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("group %d contains a duplicate or lost key", groupIndex)
			}
		}
	}
	if slices.Contains(seen, false) {
		t.Fatal("at least one valid input key was lost")
	}
	for i, groupIndex := range result.InputOrder {
		found := false
		for _, raw := range result.Groups[groupIndex].Keys {
			if bytes.Equal(raw, inputs[i]) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("input %d mapped to wrong group %d", i, groupIndex)
		}
	}
}

func TestGroupSeparatesDistinctTypesAndValues(t *testing.T) {
	codec := DefaultCodec()
	inputs := [][]byte{
		mustEncode(t, codec, IntKey(0)),
		mustEncode(t, codec, UintKey(0)),
		mustEncode(t, codec, FloatKey(0)),
		mustEncode(t, codec, StringKey("0")),
		mustEncode(t, codec, BytesKey([]byte("0"))),
		mustEncode(t, codec, NullKey()),
		mustEncode(t, codec, BoolKey(false)),
	}
	result, err := BuildGroups(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Groups) != len(inputs) {
		t.Fatalf("distinct keys collapsed into %d groups", len(result.Groups))
	}
}

func TestGroupRejectsWithoutPartialOutput(t *testing.T) {
	codec := DefaultCodec()
	inputs := [][]byte{
		mustEncode(t, codec, IntKey(1)),
		{0xff},
		mustEncode(t, codec, IntKey(2)),
	}
	result, err := BuildGroups(inputs)
	if err == nil {
		t.Fatal("BuildGroups accepted malformed key")
	}
	if result.Groups != nil || result.InputOrder != nil {
		t.Fatal("BuildGroups returned partial output")
	}
}

func TestLargeMixedGroupCorpus(t *testing.T) {
	legacy := MustCodec(ModeLegacy)
	consistent := MustCodec(ModeConsistent)
	random := rand.New(rand.NewSource(53))
	inputs := make([][]byte, 0, 24000)
	unique := make(map[string]struct{})
	for i := 0; i < 12000; i++ {
		var key Key
		switch i % 6 {
		case 0:
			key = IntKey(int64(random.Uint32()) - int64(1<<31))
		case 1:
			key = UintKey(uint64(random.Uint64()))
		case 2:
			key = FloatKey(random.NormFloat64() * 1e6)
		case 3:
			key = StringKey(string(rune(0x4e00 + i%200)))
		case 4:
			key = BytesKey([]byte{byte(i), byte(i >> 8), byte(i >> 16)})
		default:
			key = BoolKey(i&1 == 0)
		}
		canonical := mustEncode(t, consistent, key)
		semantic, err := SemanticBytes(canonical)
		if err != nil {
			t.Fatal(err)
		}
		unique[string(semantic)] = struct{}{}
		codec := consistent
		if i&1 == 0 {
			codec = legacy
		}
		inputs = append(inputs, mustEncode(t, codec, key))
		inputs = append(inputs, mustEncode(t, codec, key))
	}
	result, err := BuildGroups(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Groups) != len(unique) {
		t.Fatalf("groups=%d unique=%d", len(result.Groups), len(unique))
	}
	if len(result.InputOrder) != len(inputs) {
		t.Fatalf("input mapping length=%d want=%d", len(result.InputOrder), len(inputs))
	}
}
