# nested-codec

Nested message decoder with three independent resource budgets:
**depth**, **bytes**, and **element count**.

## Wire format

A message is a sequence of items; each item starts with a 1-byte tag:

| Tag   | Payload                                        |
|-------|------------------------------------------------|
| `0x00`| varint scalar (LEB128 u64)                     |
| `0x01`| byte string: varint length `L`, then `L` bytes |
| `0x02`| nested message: varint length `L`, then `L` bytes of items |

## Budgets

`Budgets { max_depth, max_bytes, max_elements }` are enforced
independently; the first violation aborts the decode immediately with a
distinct `DecodeError` (`DepthLimit` / `ByteLimit` / `ElementLimit`).
Decoding is iterative (explicit stack, no recursion) and keeps all
counters thread-local, so concurrent decoders never contend.

## Guarantees (covered by tests)

- Over-limit samples are rejected 100% of the time, in microseconds
  (hard requirement: under 1 s per abnormal message).
- Boundary-legal samples (exactly at each limit) succeed 100%.
- A 1M-element decoded tree keeps process VmRSS well under 192 MB.
- Budget enforcement costs < 20% throughput under full concurrency
  (measured ~6% on a 20-core host).

## Run

```sh
cargo test --release        # all guarantees
cargo run --release --bin bench   # throughput overhead numbers
```
