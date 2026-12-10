package sls

import (
	"bytes"
	"testing"
)

func TestEmptyStream(t *testing.T) {
	lists, problems := DecodeAll(nil, Limits{})
	if len(lists) != 0 || len(problems) != 0 {
		t.Fatalf("empty stream: lists=%d problems=%d", len(lists), len(problems))
	}
	dec := NewDecoder(nil, Limits{})
	if err := dec.Feed(nil); err != nil {
		t.Fatal(err)
	}
	if err := dec.Finish(); err != nil {
		t.Fatal(err)
	}
	if err := dec.Feed([]byte{1}); err != ErrDecoderFinished {
		t.Fatalf("Feed after Finish: %v", err)
	}
}

func TestEncoderLimits(t *testing.T) {
	lim := Limits{MaxItemBytes: 4, MaxBodyBytes: 13, MaxItems: 2}
	if _, err := AppendList(nil, [][]byte{{1, 2, 3, 4, 5}}, lim); err == nil {
		t.Fatal("item limit not enforced")
	}
	if _, err := AppendList(nil, [][]byte{{1, 2, 3, 4}, {5, 6}}, lim); err == nil {
		t.Fatal("body limit not enforced")
	}
	if _, err := AppendList(nil, [][]byte{{}, {}, {}}, lim); err == nil {
		t.Fatal("item count limit not enforced")
	}
	frame, err := AppendList(nil, [][]byte{{1, 2, 3, 4}, {5}}, lim)
	if err != nil {
		t.Fatal(err)
	}
	lists, problems := DecodeAll(frame, lim)
	if len(problems) != 0 || len(lists) != 1 || !equalLists(lists, []List{{Items: [][]byte{{1, 2, 3, 4}, {5}}}}) {
		t.Fatalf("custom limits round trip: lists=%v problems=%v", lists, problems)
	}
	if _, problems := DecodeAll(frame, Limits{MaxItemBytes: 4, MaxBodyBytes: 8, MaxItems: 2}); len(problems) != 1 || problems[0].Kind != ErrListTooLarge {
		t.Fatalf("decoder body limit: %+v", problems)
	}
}

func TestWriterAndAppendAgree(t *testing.T) {
	items := [][]byte{{}, []byte("alpha"), magicBytes[:], sentinelBytes[:]}
	want, err := AppendList(nil, items, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := NewEncoder(&buf, Limits{}).WriteList(items); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("writer and append differ:\n%x\n%x", buf.Bytes(), want)
	}
}
