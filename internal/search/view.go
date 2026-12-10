package search

import (
	"context"
	"fmt"
	"sync/atomic"
)

// View is a logical query-visible generation. The postings behind a View are
// immutable, so making the old view read-only never blocks serving requests.
type View struct {
	name     string
	table    *Table
	owned    bool
	readOnly atomic.Bool
}

// NewView builds and owns a new immutable table.
func NewView(name string, docs []Document) (*View, error) {
	if name == "" {
		return nil, fmt.Errorf("search: view name is required")
	}
	table, err := Build(docs)
	if err != nil {
		return nil, err
	}
	return &View{name: name, table: table, owned: true}, nil
}

// SharedView exposes the same immutable table as another logical generation.
// Sharing postings keeps the dual-serving phase inside the storage budget.
func SharedView(name string, base *View) (*View, error) {
	if name == "" || base == nil {
		return nil, fmt.Errorf("search: view name and base are required")
	}
	return &View{name: name, table: base.table}, nil
}

func (v *View) Name() string { return v.name }

func (v *View) Query(ctx context.Context, query string, limit int) ([]Hit, error) {
	return v.table.Query(ctx, query, limit)
}

func (v *View) Fingerprint() string { return v.table.Fingerprint() }

func (v *View) Vocabulary() []string { return v.table.Vocabulary() }

// MemoryBytes reports storage owned by this view. A shared view does not
// duplicate its base table's postings or document text.
func (v *View) MemoryBytes() int64 {
	if v.owned {
		return v.table.Bytes()
	}
	return 0
}

func (v *View) SameStorage(other *View) bool {
	return other != nil && v.table == other.table
}

func (v *View) SetReadOnly() { v.readOnly.Store(true) }

func (v *View) ReadOnly() bool { return v.readOnly.Load() }

// VerifyEquivalent checks the zero-result-difference invariant. The
// fingerprint is an exact digest of document text and query-visible postings;
// vocabulary queries provide an additional end-to-end result comparison.
func VerifyEquivalent(old, new *View) error {
	if old == nil || new == nil {
		return fmt.Errorf("search: both views are required")
	}
	if old.Fingerprint() != new.Fingerprint() {
		return fmt.Errorf("search: view fingerprints differ")
	}

	ctx := context.Background()
	for _, term := range old.Vocabulary() {
		want, err := old.Query(ctx, term, maxLimit)
		if err != nil {
			return err
		}
		got, err := new.Query(ctx, term, maxLimit)
		if err != nil {
			return err
		}
		if len(want) != len(got) {
			return fmt.Errorf("search: result length differs for %q", term)
		}
		for i := range want {
			if want[i] != got[i] {
				return fmt.Errorf("search: result differs for %q at position %d", term, i)
			}
		}
	}
	return nil
}
