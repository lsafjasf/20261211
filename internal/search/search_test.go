package search

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func testDocs() []Document {
	return []Document{
		{ID: "a", Text: "Go search engine"},
		{ID: "b", Text: "Go Go fast search"},
		{ID: "c", Text: "Python search"},
		{ID: "d", Text: "分布式 检索 服务"},
	}
}

func TestQueryUsesAndSemanticsAndStableOrdering(t *testing.T) {
	view, err := NewView("old", testDocs())
	if err != nil {
		t.Fatal(err)
	}
	hits, err := view.Query(context.Background(), "GO search", 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []Hit{{ID: "b", Score: 3}, {ID: "a", Score: 2}}
	if !reflect.DeepEqual(hits, want) {
		t.Fatalf("hits = %#v, want %#v", hits, want)
	}

	hits, err = view.Query(context.Background(), "检索", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ID != "d" {
		t.Fatalf("CJK hits = %#v", hits)
	}
}

func TestBuildAndSharedViewAreEquivalent(t *testing.T) {
	old, err := NewView("old", testDocs())
	if err != nil {
		t.Fatal(err)
	}
	newView, err := SharedView("new", old)
	if err != nil {
		t.Fatal(err)
	}
	if !old.SameStorage(newView) {
		t.Fatal("expected the new logical view to share immutable storage")
	}
	if err := VerifyEquivalent(old, newView); err != nil {
		t.Fatal(err)
	}
	if newView.MemoryBytes() > old.MemoryBytes()/4 {
		t.Fatalf("new view bytes %d exceed 25%% of old view bytes %d", newView.MemoryBytes(), old.MemoryBytes())
	}
}

func TestVerifyEquivalentRejectsDifferentContent(t *testing.T) {
	old, err := NewView("old", testDocs())
	if err != nil {
		t.Fatal(err)
	}
	changed := append([]Document(nil), testDocs()...)
	changed[1].Text += " changed"
	newView, err := NewView("new", changed)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyEquivalent(old, newView); err == nil {
		t.Fatal("expected a result difference")
	}
}

func TestBuildRejectsInvalidDocuments(t *testing.T) {
	cases := [][]Document{
		nil,
		{{ID: "", Text: "x"}},
		{{ID: "a", Text: "x"}, {ID: "a", Text: "y"}},
	}
	for _, docs := range cases {
		if _, err := Build(docs); err == nil {
			t.Fatalf("Build(%#v) unexpectedly succeeded", docs)
		}
	}
}

func TestQueryTruncatesAndHonorsCancellation(t *testing.T) {
	docs := make([]Document, 50)
	for i := range docs {
		docs[i] = Document{ID: string(rune('a'+i%26)) + strings.Repeat("x", i/26), Text: "common"}
	}
	view, err := NewView("v", docs)
	if err != nil {
		t.Fatal(err)
	}
	hits, err := view.Query(context.Background(), "common", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 5 {
		t.Fatalf("got %d hits, want 5", len(hits))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := view.Query(ctx, "common", 5); err == nil {
		t.Fatal("expected cancellation error")
	}
}
