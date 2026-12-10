# 20261211

TSB1 timestamp block codec with explicit delta signs and bucket-boundary
validation. See `docs/TSB1.md` for the wire format.

## Layout

- Root package `tsbucket`: `EncodeBlock`, `DecodeBlock`, options, limits and
  the structured `Error`/`BlockReport` types.
- `cmd/tsbucket`: `encode`, `decode`, `validate` and the self-contained
  `acceptance` harness.

## Usage

```sh
go build ./...

# encode one integer timestamp per token/line, then decode
tsbucket encode -in timestamps.txt -out block.tsb -bucket-width 1m
tsbucket decode -in block.tsb
tsbucket validate -in block.tsb

# full deterministic acceptance (legal corpus, illegal corpus, recovery, memory)
tsbucket acceptance -report artifacts/acceptance-report.json
```

The acceptance harness enforces 100% legal value consistency, 100% illegal
block recognition, single-block recovery within 2s and a 128 MiB memory cap.
