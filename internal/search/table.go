package search

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// Document is the immutable input used to build an inverted index table.
type Document struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Hit is a deterministic search result.
type Hit struct {
	ID    string `json:"id"`
	Score uint32 `json:"score"`
}

type posting struct {
	doc uint32
	tf  uint32
}

type span struct {
	off uint32
	n   uint32
}

// Table owns all postings and document text. Tables are immutable after Build.
// Multiple logical views can safely share one Table.
type Table struct {
	docs        []string
	terms       map[string]span
	postings    []posting
	fingerprint string
	bytes       int64
}

// Build creates an immutable inverted index. Posting lists are ordered by the
// input document order, which makes query results deterministic.
func Build(docs []Document) (*Table, error) {
	if len(docs) == 0 {
		return nil, errors.New("search: at least one document is required")
	}

	ids := make([]string, len(docs))
	seen := make(map[string]struct{}, len(docs))
	termDocs := make(map[string]map[uint32]uint32)
	for i, doc := range docs {
		if doc.ID == "" {
			return nil, fmt.Errorf("search: document %d has an empty id", i)
		}
		if _, ok := seen[doc.ID]; ok {
			return nil, fmt.Errorf("search: duplicate document id %q", doc.ID)
		}
		seen[doc.ID] = struct{}{}
		ids[i] = doc.ID

		for _, term := range tokenize(doc.Text) {
			counts := termDocs[term]
			if counts == nil {
				counts = make(map[uint32]uint32)
				termDocs[term] = counts
			}
			counts[uint32(i)]++
		}
	}

	terms := make([]string, 0, len(termDocs))
	for term := range termDocs {
		terms = append(terms, term)
	}
	sort.Strings(terms)

	table := &Table{
		docs:  ids,
		terms: make(map[string]span, len(terms)),
	}
	for _, term := range terms {
		counts := termDocs[term]
		docIDs := make([]uint32, 0, len(counts))
		for docID := range counts {
			docIDs = append(docIDs, docID)
		}
		sort.Slice(docIDs, func(i, j int) bool { return docIDs[i] < docIDs[j] })
		start := len(table.postings)
		for _, docID := range docIDs {
			table.postings = append(table.postings, posting{
				doc: docID,
				tf:  counts[docID],
			})
		}
		table.terms[term] = span{off: uint32(start), n: uint32(len(docIDs))}
	}

	table.bytes = estimateBytes(docs, table)
	table.fingerprint = fingerprint(docs, terms, table)
	return table, nil
}

func tokenize(text string) []string {
	tokens := make([]string, 0, 8)
	start := -1
	for i, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			tokens = append(tokens, strings.ToLower(text[start:i]))
			start = -1
		}
	}
	if start >= 0 {
		tokens = append(tokens, strings.ToLower(text[start:]))
	}
	return tokens
}

func estimateBytes(docs []Document, table *Table) int64 {
	var n int64
	n += int64(len(table.docs)) * int64(16+len("")) // slice + string headers
	n += int64(len(table.terms)) * 64               // conservative map entry estimate
	n += int64(len(table.postings)) * 8
	for _, doc := range docs {
		n += int64(len(doc.ID) + len(doc.Text))
	}
	return n
}

func fingerprint(docs []Document, terms []string, table *Table) string {
	h := sha256.New()
	var scratch [8]byte
	writeString := func(s string) {
		binary.LittleEndian.PutUint64(scratch[:], uint64(len(s)))
		_, _ = h.Write(scratch[:])
		_, _ = h.Write([]byte(s))
	}

	binary.LittleEndian.PutUint64(scratch[:], uint64(len(docs)))
	_, _ = h.Write(scratch[:])
	for _, doc := range docs {
		writeString(doc.ID)
		writeString(doc.Text)
	}
	for _, term := range terms {
		writeString(term)
		s := table.terms[term]
		binary.LittleEndian.PutUint32(scratch[:4], s.off)
		binary.LittleEndian.PutUint32(scratch[4:], s.n)
		_, _ = h.Write(scratch[:8])
		for _, p := range table.postings[s.off : s.off+s.n] {
			binary.LittleEndian.PutUint32(scratch[:4], p.doc)
			binary.LittleEndian.PutUint32(scratch[4:], p.tf)
			_, _ = h.Write(scratch[:8])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Fingerprint identifies the indexed content and its query-visible postings.
func (t *Table) Fingerprint() string { return t.fingerprint }

// Bytes is a conservative estimate of the table's resident storage.
func (t *Table) Bytes() int64 { return t.bytes }

// Vocabulary returns every indexed term in sorted order.
func (t *Table) Vocabulary() []string {
	terms := make([]string, 0, len(t.terms))
	for term := range t.terms {
		terms = append(terms, term)
	}
	sort.Strings(terms)
	return terms
}
