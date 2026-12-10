package boundednested_test

import (
	"math/rand"
	"testing"

	"boundednested"
	"boundednested/internal/baseline"
	"boundednested/internal/corpus"
)

var benchmarkSink uint64

func BenchmarkParseBounded(b *testing.B) {
	inputs := benchmarkInputs(b, 512)
	b.ReportAllocs()
	b.SetBytes(totalBytes(inputs))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		root, err := boundednested.Parse(inputs[i%len(inputs)])
		if err != nil {
			b.Fatal(err)
		}
		benchmarkSink += root.Count()
	}
}

func BenchmarkParseBaseline(b *testing.B) {
	inputs := benchmarkInputs(b, 512)
	b.ReportAllocs()
	b.SetBytes(totalBytes(inputs))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		root, err := baseline.Parse(inputs[i%len(inputs)])
		if err != nil {
			b.Fatal(err)
		}
		benchmarkSink += root.Count
	}
}

func benchmarkInputs(tb testing.TB, count int) [][]byte {
	tb.Helper()
	r := rand.New(rand.NewSource(1))
	inputs := make([][]byte, count)
	for i := range inputs {
		root, err := corpus.Legal(r)
		if err != nil {
			tb.Fatal(err)
		}
		data, err := boundednested.Encode(root)
		if err != nil {
			tb.Fatal(err)
		}
		inputs[i] = data
	}
	return inputs
}

func totalBytes(inputs [][]byte) int64 {
	var total int64
	for _, input := range inputs {
		total += int64(len(input))
	}
	return total
}
