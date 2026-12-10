package mixedkeys

import (
	"bytes"
	"cmp"
	"slices"
)

// Sort validates all keys and returns a new slice in semantic order. Stable
// ordering is explicit: equal keys retain their input order.
func Sort(encoded [][]byte) ([][]byte, error) {
	type record struct {
		key     []byte
		ordinal int
	}
	records := make([]record, len(encoded))
	for i, key := range encoded {
		if err := Validate(key); err != nil {
			return nil, err
		}
		records[i] = record{key: key, ordinal: i}
	}
	slices.SortFunc(records, func(a, b record) int {
		if order := Compare(a.key, b.key); order != 0 {
			return order
		}
		return cmp.Compare(a.ordinal, b.ordinal)
	})
	out := make([][]byte, len(records))
	for i := range records {
		out[i] = records[i].key
	}
	return out, nil
}

// Group partitions every valid key into exactly one semantic-equality group.
// Groups are returned in semantic order. Keys inside a group retain input
// order. No key is skipped: malformed input fails the whole operation.
type Group struct {
	Canonical []byte
	Keys      [][]byte
}

type GroupResult struct {
	Groups []Group
	// InputOrder maps each input ordinal to the index of its group in Groups.
	InputOrder []int
}

func BuildGroups(encoded [][]byte) (GroupResult, error) {
	type record struct {
		key       []byte
		canonical []byte
		ordinal   int
	}
	records := make([]record, len(encoded))
	for i, key := range encoded {
		if err := Validate(key); err != nil {
			return GroupResult{}, err
		}
		canonical, err := SemanticBytes(key)
		if err != nil {
			return GroupResult{}, err
		}
		records[i] = record{key: key, canonical: canonical, ordinal: i}
	}
	slices.SortFunc(records, func(a, b record) int {
		if order := bytes.Compare(a.canonical, b.canonical); order != 0 {
			return order
		}
		return cmp.Compare(a.ordinal, b.ordinal)
	})

	groups := make([]Group, 0)
	inputOrder := make([]int, len(records))
	for _, record := range records {
		if len(groups) == 0 || !bytes.Equal(groups[len(groups)-1].Canonical, record.canonical) {
			groups = append(groups, Group{
				Canonical: record.canonical,
				Keys:      make([][]byte, 0, 1),
			})
		}
		last := len(groups) - 1
		groups[last].Keys = append(groups[last].Keys, record.key)
		inputOrder[record.ordinal] = last
	}
	return GroupResult{Groups: groups, InputOrder: inputOrder}, nil
}
