package sls

import (
	"fmt"
	"testing"
)

var (
	benchSinkInt  int
	benchSinkByte byte
)

func makeBenchStream(lists, itemsPerList, itemSize int) []byte {
	item := make([]byte, itemSize)
	for i := range item {
		item[i] = byte(i)
	}
	items := make([][]byte, itemsPerList)
	for i := range items {
		items[i] = item
	}
	frame, err := AppendList(nil, items, Limits{})
	if err != nil {
		panic(err)
	}
	out := make([]byte, 0, len(frame)*lists)
	for i := 0; i < lists; i++ {
		out = append(out, frame...)
	}
	return out
}

func consumeEvent(e Event) error {
	switch e.Type {
	case EventItem:
		benchSinkInt += len(e.Item)
		if len(e.Item) > 0 {
			benchSinkByte = e.Item[0]
		}
	case EventListEnd:
		benchSinkInt++
	}
	return nil
}

// baselineEvents is the fair trusted-input baseline: same wire format, same
// Handler and Event copies, but no recovery and no chunk-boundary state.
//
//go:noinline
func baselineEvents(data []byte, handle Handler) error {
	lists := 0
	for len(data) > 0 {
		if be32(data) != Magic {
			return fmt.Errorf("baseline: bad magic")
		}
		list := uint64(lists)
		bodyLen := int(be32(data[4:]))
		body := data[8 : 8+bodyLen]
		if err := handle(Event{Type: EventListStart, List: list}); err != nil {
			return err
		}
		itemIndex := uint32(0)
		for len(body) > 0 {
			n := int(be32(body))
			item := body[4 : 4+n]
			if err := handle(Event{
				Type:      EventItem,
				List:      list,
				Item:      item,
				ItemIndex: itemIndex,
			}); err != nil {
				return err
			}
			itemIndex++
			body = body[4+n:]
		}
		if err := handle(Event{Type: EventListEnd, List: list, ItemIndex: itemIndex}); err != nil {
			return err
		}
		data = data[8+bodyLen+4:]
		lists++
	}
	return nil
}

func BenchmarkDecodeIncremental64K(b *testing.B) {
	data := makeBenchStream(1000, 32, 64)
	chunk := 64 << 10
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		salt := byte(i)
		d := NewDecoder(func(e Event) error {
			switch e.Type {
			case EventItem:
				benchSinkInt += len(e.Item)
				if len(e.Item) > 0 {
					benchSinkByte ^= e.Item[int(salt)%len(e.Item)]
				}
			case EventListEnd:
				benchSinkInt++
			}
			return nil
		}, Limits{})
		for off := 0; off < len(data); off += chunk {
			end := off + chunk
			if end > len(data) {
				end = len(data)
			}
			if err := d.Feed(data[off:end]); err != nil {
				b.Fatal(err)
			}
		}
		if err := d.Finish(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeIncremental1B(b *testing.B) {
	data := makeBenchStream(100, 8, 16)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d := NewDecoder(consumeEvent, Limits{})
		for off := 0; off < len(data); off++ {
			if err := d.Feed(data[off : off+1]); err != nil {
				b.Fatal(err)
			}
		}
		if err := d.Finish(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeOneShot(b *testing.B) {
	data := makeBenchStream(1000, 32, 64)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		salt := byte(i)
		d := NewDecoder(func(e Event) error {
			if e.Type == EventItem {
				benchSinkInt += len(e.Item)
				benchSinkByte ^= e.Item[int(salt)%len(e.Item)]
			}
			return nil
		}, Limits{})
		if err := d.Feed(data); err != nil {
			b.Fatal(err)
		}
		if err := d.Finish(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeBaseline(b *testing.B) {
	data := makeBenchStream(1000, 32, 64)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		salt := byte(i)
		err := baselineEvents(data, func(e Event) error {
			if e.Type == EventItem {
				benchSinkInt += len(e.Item)
				benchSinkByte ^= e.Item[int(salt)%len(e.Item)]
			}
			return nil
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncode(b *testing.B) {
	data := makeBenchStream(1000, 32, 64)
	items := make([][]byte, 32)
	for i := range items {
		items[i] = data[12 : 12+64]
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		dst, err := AppendList(nil, items, Limits{})
		if err != nil {
			b.Fatal(err)
		}
		benchSinkInt += len(dst)
	}
}
