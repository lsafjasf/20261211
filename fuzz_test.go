package sls

import (
	"math/rand"
	"testing"
)

func FuzzChunkInvariance(f *testing.F) {
	legal, err := AppendList(nil, [][]byte{[]byte("one"), {}, []byte("three")}, Limits{})
	if err != nil {
		f.Fatal(err)
	}
	f.Add([]byte{}, uint8(1))
	f.Add(legal, uint8(2))
	f.Add(withoutSentinel(legal), uint8(3))
	f.Add(withExtraSentinels(legal, 2), uint8(5))
	f.Add(legal[:len(legal)-1], uint8(7))
	f.Add(append([]byte("junk"), legal...), uint8(11))
	f.Fuzz(func(t *testing.T, data []byte, seed uint8) {
		wantLists, wantProblems := DecodeAll(data, Limits{})
		sizes := []int{int(seed%64) + 1, 1, 3, 17}
		gotLists, gotProblems := collectChunks(data, sizes, Limits{})
		if !equalLists(gotLists, wantLists) || !equalProblems(gotProblems, wantProblems) {
			t.Fatalf("seed %d: lists=%s/%s problems=%s/%s", seed,
				summarizeLists(gotLists), summarizeLists(wantLists),
				summarizeProblems(gotProblems), summarizeProblems(wantProblems))
		}
	})
}

func TestRandomBytesChunkInvariance(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for trial := 0; trial < 500; trial++ {
		data := make([]byte, rng.Intn(512))
		rng.Read(data)
		wantLists, wantProblems := DecodeAll(data, Limits{})
		gotLists, gotProblems := collectChunks(data, []int{1, 2, 5, 13}, Limits{})
		if !equalLists(gotLists, wantLists) || !equalProblems(gotProblems, wantProblems) {
			t.Fatalf("trial %d: lists=%s/%s problems=%s/%s", trial,
				summarizeLists(gotLists), summarizeLists(wantLists),
				summarizeProblems(gotProblems), summarizeProblems(wantProblems))
		}
	}
}
