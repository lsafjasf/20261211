# VEXF wire format

All integer fields are little-endian. `u16` and `u32` below mean unsigned
16-bit and 32-bit integers.

## Record

The fixed record header is 12 bytes.

| Offset | Size | Field |
| ---: | ---: | --- |
| 0 | 4 | magic, ASCII `VEXF` |
| 4 | 2 | record format version, currently `1` |
| 6 | 2 | record flags |
| 8 | 4 | body length in bytes |

The body immediately follows the header. A new record starts exactly
`12 + body_length` bytes after the current record starts.

## Body

| Offset | Size | Field |
| ---: | ---: | --- |
| 0 | 4 | core payload length |
| 4 | N | core payload |
| `4 + N` | 4 | extension count |
| `8 + N` | variable | extension entries |

Each extension entry has a 10-byte header followed by its payload.

| Offset | Size | Field |
| ---: | ---: | --- |
| 0 | 2 | extension ID |
| 2 | 2 | extension schema version |
| 4 | 2 | extension flags |
| 6 | 4 | payload length |
| 10 | M | payload |

The extension count, all extension lengths, and the core length must exactly
consume the body. Trailing or missing bytes are record-level errors.

## Unknown extensions

An extension is known only when the registry contains the exact
`(extension ID, extension version)` pair. An unknown extension:

1. Keeps its position in the decoded extension list.
2. Keeps its header metadata and payload bytes available to the caller.
3. Is skipped using its own payload length.
4. Does not prevent later extensions in the same record from being parsed.

No minimum or maximum payload size is implied for an unknown extension.
Extension flags are preserved but are not interpreted by this version.

## Record isolation

The streaming reader uses the record body length to consume a complete frame
before returning an error for that frame. Consequently:

- A bad extension length, bad core length, bad extension count, or unsupported
  body content affects only that record. The next call starts at the next
  record.
- A record body larger than the configured limit is skipped without
  allocation, then reported as `FrameTooLarge`.
- An unsupported record format version is skipped by body length, then
  reported as `UnsupportedFormatVersion`.
- Truncated input cannot be advanced past; it is reported as a stream error.
- A bad magic value means the frame boundary is no longer trustworthy and is
  reported immediately. An external resynchronizer is required.

## Registry state machine

For each extension ID, the registry stores one active version and the set of
accepted historical versions.

Given an active version `A` and an attempted version `V`:

| Condition | Result | State change |
| --- | --- | --- |
| no active version | accepted | active becomes `V` |
| `V > A` | accepted | active becomes `V`; `A` remains known |
| `V == A` | `DuplicateRegistration` | none |
| `V < A` | `VersionRollback` | none |

This ordering is the complete classification rule. In particular, a rejected
rollback does not become a duplicate on retry, and all conflict results leave
both the active version and the known-version set unchanged.

## Resource bounds

- Default maximum body length: 8 MiB (`8 * 1024 * 1024`).
- The in-memory decoder validates the body limit before constructing extension
  views.
- The extension count is rejected when it cannot fit in the remaining body:
  each entry requires at least its 10-byte header.
- The streaming reader retains one body buffer plus the descriptor vector for
  one record. It does not retain a whole stream.
- A descriptor is required by test to be at most 32 bytes. At the default body
  limit, even the densest possible extension chain therefore stays well below
  the 128 MiB process-memory budget.
