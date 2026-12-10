// Command perfcheck compares the recovering incremental decoder with a
// trusted-input baseline over the same SLS/1 stream.
package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"time"

	"sls"
)

var (
	salt byte
	acc  uint64
)

func consume(e sls.Event) error {
	if e.Type == sls.EventItem && len(e.Item) > 0 {
		acc += uint64(e.Item[int(salt)%len(e.Item)])
	}
	return nil
}

//go:noinline
func baseline(data []byte, handle sls.Handler) error {
	lists := 0
	for len(data) > 0 {
		if binary.BigEndian.Uint32(data) != sls.Magic {
			return fmt.Errorf("bad magic")
		}
		list := uint64(lists)
		bodyLen := int(binary.BigEndian.Uint32(data[4:]))
		body := data[8 : 8+bodyLen]
		if err := handle(sls.Event{Type: sls.EventListStart, List: list}); err != nil {
			return err
		}
		itemIndex := uint32(0)
		for len(body) > 0 {
			n := int(binary.BigEndian.Uint32(body))
			item := body[4 : 4+n]
			if err := handle(sls.Event{
				Type:      sls.EventItem,
				List:      list,
				Item:      item,
				ItemIndex: itemIndex,
			}); err != nil {
				return err
			}
			itemIndex++
			body = body[n+4:]
		}
		if err := handle(sls.Event{
			Type:      sls.EventListEnd,
			List:      list,
			ItemIndex: itemIndex,
		}); err != nil {
			return err
		}
		data = data[8+bodyLen+4:]
		lists++
	}
	return nil
}

func makeStream() []byte {
	item := make([]byte, 64)
	for i := range item {
		item[i] = byte(i*7 + 3)
	}
	items := make([][]byte, 32)
	for i := range items {
		items[i] = item
	}
	frame, err := sls.AppendList(nil, items, sls.Limits{})
	if err != nil {
		panic(err)
	}
	out := make([]byte, 0, len(frame)*1000)
	for i := 0; i < 1000; i++ {
		out = append(out, frame...)
	}
	return out
}

func runBaseline(data []byte, n int) time.Duration {
	start := time.Now()
	for i := 0; i < n; i++ {
		salt = byte(i)
		if err := baseline(data, consume); err != nil {
			panic(err)
		}
	}
	return time.Since(start)
}

func runIncremental(data []byte, n int, chunk int) time.Duration {
	dec := sls.NewDecoder(consume, sls.Limits{})
	start := time.Now()
	for i := 0; i < n; i++ {
		salt = byte(i)
		dec.Reset()
		for off := 0; off < len(data); off += chunk {
			end := off + chunk
			if end > len(data) {
				end = len(data)
			}
			if err := dec.Feed(data[off:end]); err != nil {
				panic(err)
			}
		}
		if err := dec.Finish(); err != nil {
			panic(err)
		}
	}
	return time.Since(start)
}

func median(v []float64) float64 {
	sort.Float64s(v)
	return v[len(v)/2]
}

func main() {
	data := makeStream()
	const rounds = 5
	const iters = 500
	chunk := 64 << 10
	if len(os.Args) > 1 {
		fmt.Sscanf(os.Args[1], "%d", &chunk)
	}
	runBaseline(data, 50)
	runIncremental(data, 50, chunk)

	var baseMBps, incMBps []float64
	bytes := float64(len(data) * iters)
	for r := 0; r < rounds; r++ {
		base := runBaseline(data, iters)
		inc := runIncremental(data, iters, chunk)
		baseMBps = append(baseMBps, bytes/1e6/base.Seconds())
		incMBps = append(incMBps, bytes/1e6/inc.Seconds())
	}
	base := median(baseMBps)
	inc := median(incMBps)
	ratio := inc / base
	fmt.Printf("stream=%d bytes chunk=%d\n", len(data), chunk)
	fmt.Printf("baseline:    %9.1f MB/s (median of %d)\n", base, rounds)
	fmt.Printf("incremental: %9.1f MB/s (median of %d)\n", inc, rounds)
	fmt.Printf("ratio:       %.4f\n", ratio)
	fmt.Printf("acc=%d\n", acc)
	if ratio < 0.90 {
		fmt.Fprintf(os.Stderr, "FAIL: incremental throughput dropped %.2f%% (limit 10%%)\n",
			(1-ratio)*100)
		os.Exit(1)
	}
}
