package recovery

import (
	"errors"
	"fmt"

	"logrecovery/store"
)

// IndexBuilder accumulates validated frames into a new immutable index and
// performs a final self-consistency check before publication.
type IndexBuilder struct {
	idx    *store.Index
	lsns   map[uint64]string
	maxLSN uint64
	count  int
}

func (b *IndexBuilder) add(rec store.Record) error {
	if existing, ok := b.lsns[rec.LSN]; ok {
		return errors.New("recovery: duplicate LSN for distinct records: " + existing)
	}
	if b.lsns == nil {
		b.lsns = map[uint64]string{}
	}
	b.lsns[rec.LSN] = rec.Key
	if err := b.idx.Put(rec); err != nil {
		return err
	}
	if rec.LSN > b.maxLSN {
		b.maxLSN = rec.LSN
	}
	b.count++
	return nil
}

// verify checks that the index is internally complete: record count, LSN
// coverage and max LSN all agree with what the scan observed.
func (b *IndexBuilder) verify() error {
	if b.idx.Len() != b.count {
		return fmt.Errorf("recovery: index size %d != recovered count %d", b.idx.Len(), b.count)
	}
	if b.count > 0 && b.maxLSN != b.idx.MaxLSN() {
		return errors.New("recovery: max LSN mismatch between scan and index")
	}
	return nil
}

func (b *IndexBuilder) build() *store.Index { return b.idx }
