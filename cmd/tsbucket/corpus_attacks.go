package main

import (
	"encoding/binary"
	"hash/crc32"
	"math"
	"math/rand"

	"tsbucket"
)

// attackCategory maps each corrupted block to the acceptance category it must
// be rejected under. Categories follow the tsbucket-acceptance/v1 vocabulary.
type attackBlock struct {
	category string
	data     []byte
}

func withChecksum(body []byte) []byte {
	out := make([]byte, len(body)+tsbucket.CRCmdSize)
	copy(out, body)
	binary.BigEndian.PutUint32(out[len(body):], crc32.ChecksumIEEE(body))
	return out
}

func legalBlock(rng *rand.Rand) []byte {
	width, values := generateLegalSequence(rng, 12)
	if len(values) < 2 {
		values = append(values, values[0]+1)
	}
	block, _, err := tsbucket.EncodeBlock(values, tsbucket.WithBucketWidth(width))
	if err != nil {
		panic(err)
	}
	return block
}

func legalBody(rng *rand.Rand) (body []byte, width int64) {
	block := legalBlock(rng)
	return block[:len(block)-tsbucket.CRCmdSize], int64(binary.BigEndian.Uint64(block[5:13]))
}

// runIllegalCorpus produces the same category counts as the reference
// acceptance harness: 15,500 blocks across twelve rejection categories.
func runIllegalCorpus(rng *rand.Rand) []attackBlock {
	var blocks []attackBlock
	add := func(category string, data []byte) {
		blocks = append(blocks, attackBlock{category, data})
	}

	repeat := func(n int, fn func() attackBlock) {
		for i := 0; i < n; i++ {
			blocks = append(blocks, fn())
		}
	}

	repeat(1000, func() attackBlock {
		b := legalBlock(rng)
		b[0] = 'X'
		return attackBlock{"bad_magic", b}
	})
	repeat(1000, func() attackBlock {
		body, _ := legalBody(rng)
		body[4] = []byte{0x00, 0x04, 0x07, 0xFF}[rng.Intn(4)]
		return attackBlock{"bad_flags", withChecksum(body)}
	})
	repeat(1000, func() attackBlock {
		body, _ := legalBody(rng)
		bad := []int64{0, -1, 1<<62 + 1, math.MinInt64}
		binary.BigEndian.PutUint64(body[5:], uint64(bad[rng.Intn(len(bad))]))
		return attackBlock{"bad_bucket_width", withChecksum(body)}
	})
	repeat(500, func() attackBlock {
		b := legalBlock(rng)
		b[len(b)-1] ^= 0xFF
		return attackBlock{"crc_tamper", b}
	})
	repeat(1000, func() attackBlock {
		b := legalBlock(rng)
		b = append(b, 0)
		return attackBlock{"trailing_bytes", b}
	})

	// truncated_tail is the largest bucket: header cuts, payload cuts and
	// missing CRC trailer.
	repeat(4000, func() attackBlock {
		b := legalBlock(rng)
		cut := tsbucket.HeaderSize + rng.Intn(len(b)-tsbucket.HeaderSize)
		return attackBlock{"truncated_tail", b[:cut]}
	})

	repeat(1000, func() attackBlock {
		body, _ := legalBody(rng)
		// Flip the first delta sign byte into an illegal tag.
		body[tsbucket.HeaderSize] = []byte{2, 0x80, 0x7F}[rng.Intn(3)]
		return attackBlock{"bad_sign", withChecksum(body)}
	})
	repeat(500, func() attackBlock {
		body, _ := legalBody(rng)
		// negative-zero: sign=negative with a zero magnitude.
		body[tsbucket.HeaderSize] = 1
		body[tsbucket.HeaderSize+1] = 0
		return attackBlock{"negative_zero_sign", withChecksum(body)}
	})

	repeat(2000, func() attackBlock {
		body, _ := legalBody(rng)
		if rng.Intn(2) == 0 {
			// Corrupt the first bucket-jump magnitude so the recorded jump no
			// longer matches the boundary implied by the reconstructed value.
			// Pick a delta that actually changes the varint's decoded value.
			pos := tsbucket.HeaderSize + 1 // skip delta sign
			for pos < len(body) && body[pos]&0x80 != 0 {
				pos++
			}
			pos++ // end of magnitude varint
			pos++ // jump sign byte
			if pos < len(body) {
				original := body[pos]
				body[pos] = original + byte(7+rng.Intn(50))
				if body[pos] == original {
					body[pos] = original ^ 0x0F
				}
			}
		} else {
			// Flip checksum without touching payload.
			b := withChecksum(body)
			b[len(b)-2] ^= 0x01
			return attackBlock{"checksum_or_payload_tamper", b}
		}
		return attackBlock{"checksum_or_payload_tamper", withChecksum(body)}
	})

	repeat(1000, func() attackBlock {
		body, width := legalBody(rng)
		// Walk the first record: delta sign byte, magnitude varint groups,
		// then the bucket-jump sign byte which we corrupt.
		pos := tsbucket.HeaderSize + 1 // skip delta sign
		for pos < len(body) && body[pos]&0x80 != 0 {
			pos++
		}
		pos++ // consume final magnitude group; pos now at jump sign
		if pos < len(body) {
			// Flip between positive and negative while keeping it a valid tag.
			if body[pos] == 0 {
				body[pos] = 1
			} else {
				body[pos] = 0
			}
		}
		_ = width
		return attackBlock{"cross_bucket_jump", withChecksum(body)}
	})

	repeat(2000, func() attackBlock {
		// A valid block containing a negative delta, decoded under the
		// non-decreasing profile.
		values := []int64{1_000, 1_000 - int64(rng.Intn(900)+1)}
		block, _, _ := tsbucket.EncodeBlock(values)
		return attackBlock{"negative_delta", block}
	})

	repeat(500, func() attackBlock {
		body, _ := legalBody(rng)
		binary.BigEndian.PutUint32(body[13:], uint32(tsbucket.HardMaxCount+1+rng.Intn(100)))
		return attackBlock{"count_limit", withChecksum(body)}
	})

	_ = add
	return blocks
}
