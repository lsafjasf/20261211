# KVID/1 wire specification

Status: normative. All integer locations are byte offsets.

## Record

A KVID is exactly 16 bytes:

```text
0..1    magic      0x4b 0x56 ("KV")
2       layout     see below
3       layout_ok  bitwise complement of layout
4..11   time       unsigned integer, 48-bit maximum
12..13  sequence   unsigned 16-bit integer
14..15  node       unsigned 16-bit integer
```

Canonical records use big-endian storage for `time`, `sequence`, and `node`.
The two high bytes of `time` are zero. Decoders must reject a non-zero high
half before accepting a record.

## Layout byte

```text
7..6  group
5..3  time version
2..0  reserved
```

Group values:

| bits | name | payload order |
| --- | --- | --- |
| `00` | canonical | big-endian |
| `01` | legacy little | little-endian |
| `10` | legacy big | big-endian |
| `11` | invalid | rejected |

Time versions:

| bits | name | meaning of `time` |
| --- | --- | --- |
| `001` | v1 | seconds since Unix epoch |
| `010` | v2 | milliseconds since Unix epoch |
| other | invalid | rejected |

Reserved bits are all zero.

The only accepted layout bytes are therefore:

| group | version | layout | layout_ok |
| --- | --- | --- | --- |
| canonical | v1 | `0x08` | `0xf7` |
| canonical | v2 | `0x10` | `0xef` |
| legacy little | v1 | `0x48` | `0xb7` |
| legacy little | v2 | `0x50` | `0xaf` |
| legacy big | v1 | `0x88` | `0x77` |
| legacy big | v2 | `0x90` | `0x6f` |

Canonical encoding emits only group `00`. Version is retained. `canonicalize`
clears the two group bits and rewrites the complement; for legacy little it
also swaps each payload field to big-endian. This is the unique verifiable
form of the triple `(group, version, reserved)`.

## Validation order

Implementations must reject a record when any of these is false:

1. The input is exactly one record (16 bytes).
2. Bytes 0 and 1 are `0x4b` and `0x56`.
3. `layout_ok == layout ^ 0xff`.
4. `layout` is one of the six values in the table.
5. Reserved bits are zero.
6. Group is `00`, `01`, or `10`; version is v1 or v2.
7. The high 16 bits of `time` are zero.

Canonical `Decode` additionally rejects groups `01` and `10`. Migration uses
the same validation and then emits group `00`.

## Canonicalization invariants

For a valid canonical input `x`:

```text
canonicalize(x) = x              (byte-identical)
canonicalize(canonicalize(x)) = x
```

For any valid legacy input `y`:

```text
decode(canonicalize(y)) = decode_legacy(y)
canonicalize(canonicalize(y)) = canonicalize(y)
```

The second result is always a canonical record whose group bits are zero.

## Batch behavior

Batch conversion processes records in order. If record `n` is invalid, records
`0..n-1` may already be rewritten and the function reports `n` as processed.
The stream API uses one buffer of at most 64 MiB. It does not retain the full
input or output in memory.

## Reference vector

```text
time       0x0123456789ab
sequence   0xbeef
node       0x1234
version    2
group      canonical

4b 56 10 ef 00 00 01 23 45 67 89 ab be ef 12 34
```

The corresponding legacy little-endian record is:

```text
4b 56 50 af ab 89 67 45 23 01 00 00 ef be 34 12
```
