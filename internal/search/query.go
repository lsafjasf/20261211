package search

import (
	"context"
	"sort"
)

const (
	defaultLimit = 20
	maxLimit     = 1000
)

// Query resolves all query terms with AND semantics. Results are ordered by
// summed term frequency and then document ID for stable cross-view equality.
func (t *Table) Query(ctx context.Context, query string, limit int) ([]Hit, error) {
	tokens := tokenize(query)
	if len(tokens) == 0 {
		return []Hit{}, nil
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}

	unique := make(map[string]struct{}, len(tokens))
	spans := make([]span, 0, len(tokens))
	for _, token := range tokens {
		if _, ok := unique[token]; ok {
			continue
		}
		unique[token] = struct{}{}
		s, ok := t.terms[token]
		if !ok {
			return []Hit{}, nil
		}
		spans = append(spans, s)
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].n < spans[j].n })

	hits := make([]Hit, 0, 16)
	shortest := t.postings[spans[0].off : spans[0].off+spans[0].n]
	for i, candidate := range shortest {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		score := candidate.tf
		matched := true
		for _, s := range spans[1:] {
			tf, ok := lookup(t.postings[s.off:s.off+s.n], candidate.doc)
			if !ok {
				matched = false
				break
			}
			score += tf
		}
		if matched {
			hits = append(hits, Hit{ID: t.docs[candidate.doc], Score: score})
		}
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ID < hits[j].ID
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func lookup(postings []posting, doc uint32) (uint32, bool) {
	lo, hi := 0, len(postings)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if postings[mid].doc < doc {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < len(postings) && postings[lo].doc == doc {
		return postings[lo].tf, true
	}
	return 0, false
}
