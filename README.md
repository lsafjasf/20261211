# 20261211

Repository initialized for 20261211.

## Bounded strict unsigned LEB128 (Base128) uint64 decoder

`leb128.DecodeUvarint` decodes one canonical Protocol Buffers-style uint64
varint under a hard 10-byte bound and never reads past it or panics. Every
input receives one stable classification:

| Status | Rule |
| --- | --- |
| `valid` | terminates within 10 bytes, fits 64 bits, no redundant zero group |
| `overflow` | ten continuation bytes (no terminator in bound), or a 10th byte payload > 1, or a sequence longer than the bound |
| `non_canonical` | terminates inside the bound but the final payload group is zero (redundant leading zero group / extra terminator) |
| `truncated` | the buffer ends with the continuation bit still set before a terminator appears |

Classification precedence is deterministic: once ten bytes are seen without a
terminator the sequence is `overflow`; a terminator inside the bound is
`overflow` only when the 10th payload exceeds the single 64th bit; otherwise a
zero final payload is `non_canonical`; running out of bytes is `truncated`.

The lenient reference loop `leb128.BaselineDecodeUvarint` is retained for
field-boundary and throughput comparison. For every valid field the strict
decoder consumes the same number of bytes, so adjacent field boundaries do
not move.

### Layout

- `leb128/varint.go` — strict decoder, baseline decoder, canonical encoder.
- `leb128/reader.go` — sequential back-to-back field reader.
- `leb128/*_test.go` — classification, round-trip, boundary, exhaustive and
  randomized no-panic tests.
- `cmd/stress` — 100k mutation harness (25k per family), round-trip audit,
  peak-RSS measurement and 3-repeat throughput gate; writes
  `artifacts/acceptance-report.json` and exits non-zero on any failed gate.

### Run

```sh
go test ./...
go run ./cmd/stress
```

The mutation corpus uses fixed RNG seeds, so the report is reproducible.
Current gates: zero abnormal terminations, zero classification errors,
100% legal-value restoration, zero boundary violations, peak RSS below 64 MiB,
and strict throughput within 25% of the baseline.
