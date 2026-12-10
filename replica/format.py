from __future__ import annotations

import hashlib
import json
import os
import struct
import zlib
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import BinaryIO, Iterable, Iterator

SNAPSHOT_MAGIC = b"RCSNAP01"
SNAPSHOT_FOOTER = b"RCSEND01"
SNAPSHOT_HEADER = struct.Struct("<I")
RECORD_HEADER = struct.Struct("<HH")
SNAPSHOT_DIGEST_SIZE = 32
SNAPSHOT_FOOTER_SIZE = len(SNAPSHOT_FOOTER) + SNAPSHOT_DIGEST_SIZE

WAL_MAGIC = b"RCWAL001"
FRAME_MAGIC = b"RCWFR001"
FRAME_HEADER = struct.Struct("<QIIIQQ")
WAL_DIGEST_SIZE = 32
EVENT_HEADER = struct.Struct("<QBHH")

PUT = 1
DELETE = 2


class FormatError(ValueError):
    """The snapshot or WAL is malformed or corrupt."""


class SnapshotMismatch(FormatError):
    """The WAL is not anchored to the replica's pinned snapshot."""


@dataclass(frozen=True, slots=True)
class SnapshotInfo:
    path: Path
    snapshot_id: str
    base_seq: int
    key_count: int
    value_size: int
    data_offset: int
    file_size: int
    sha256: str
    digest: bytes


@dataclass(frozen=True, slots=True)
class Event:
    seq: int
    op: int
    key: bytes
    value: bytes | None

    def __post_init__(self) -> None:
        if self.seq <= 0:
            raise ValueError("event sequence must be positive")
        if self.op not in (PUT, DELETE):
            raise ValueError("invalid event operation")
        if not isinstance(self.key, bytes) or not self.key:
            raise ValueError("event key must be non-empty bytes")
        if self.op == PUT:
            if not isinstance(self.value, bytes) or not self.value:
                raise ValueError("put event requires bytes value")
        elif self.value is not None:
            raise ValueError("delete event must not carry a value")


@dataclass(frozen=True, slots=True)
class WalFrame:
    index: int
    first_seq: int
    last_seq: int
    events: tuple[Event, ...]
    offset_start: int
    offset_end: int
    wire_bytes: int


@dataclass(frozen=True, slots=True)
class WalInfo:
    path: Path
    snapshot_id: str
    snapshot_sha256: str
    base_seq: int
    header_offset: int
    file_size: int
    frame_count: int
    event_count: int
    bytes_written: int
    last_seq: int


def _sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as stream:
        while chunk := stream.read(1024 * 1024):
            digest.update(chunk)
    return digest.hexdigest()


def _read_exact(stream: BinaryIO, size: int, what: str) -> bytes:
    payload = stream.read(size)
    if len(payload) != size:
        raise FormatError(f"truncated {what}")
    return payload


def create_snapshot(
    path: str | Path,
    records: Iterable[tuple[bytes, bytes]],
    *,
    snapshot_id: str,
    base_seq: int,
    key_count: int,
    value_size: int = 96,
) -> SnapshotInfo:
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    header = {
        "format": "rcsnap/1",
        "snapshot_id": snapshot_id,
        "base_seq": base_seq,
        "key_count": key_count,
        "value_size": value_size,
        "created_at_utc": datetime.now(timezone.utc).isoformat(),
    }
    header_bytes = json.dumps(header, separators=(",", ":"), sort_keys=True).encode()
    prefix = SNAPSHOT_MAGIC + SNAPSHOT_HEADER.pack(len(header_bytes)) + header_bytes
    tmp_path = path.with_name(f".{path.name}.tmp-{os.getpid()}")
    file_hash = hashlib.sha256()
    content_hash = hashlib.sha256()
    actual_count = 0
    try:
        with tmp_path.open("wb") as stream:
            stream.write(prefix)
            file_hash.update(prefix)
            for key, value in records:
                if len(key) > 0xFFFF or len(value) > 0xFFFF:
                    raise FormatError("snapshot key or value is too large")
                if len(value) != value_size:
                    raise FormatError("snapshot value size does not match header")
                record = RECORD_HEADER.pack(len(key), len(value)) + key + value
                stream.write(record)
                file_hash.update(record)
                content_hash.update(record)
                actual_count += 1
            if actual_count != key_count:
                raise FormatError(
                    f"snapshot record count {actual_count} != declared {key_count}"
                )
            footer = SNAPSHOT_FOOTER + content_hash.digest()
            stream.write(footer)
            file_hash.update(footer)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(tmp_path, path)
    except BaseException:
        tmp_path.unlink(missing_ok=True)
        raise
    return SnapshotInfo(
        path=path,
        snapshot_id=snapshot_id,
        base_seq=base_seq,
        key_count=key_count,
        value_size=value_size,
        data_offset=len(prefix),
        file_size=path.stat().st_size,
        sha256=file_hash.hexdigest(),
        digest=content_hash.digest(),
    )


def open_snapshot(path: str | Path, *, verify_file_hash: bool = True) -> SnapshotInfo:
    path = Path(path)
    with path.open("rb") as stream:
        if _read_exact(stream, len(SNAPSHOT_MAGIC), "snapshot magic") != SNAPSHOT_MAGIC:
            raise FormatError("invalid snapshot magic")
        header_len = SNAPSHOT_HEADER.unpack(
            _read_exact(stream, SNAPSHOT_HEADER.size, "snapshot header length")
        )[0]
        try:
            header = json.loads(
                _read_exact(stream, header_len, "snapshot header").decode("utf-8")
            )
        except (UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise FormatError("invalid snapshot header JSON") from exc
        file_size = path.stat().st_size
        if file_size < stream.tell() + SNAPSHOT_FOOTER_SIZE:
            raise FormatError("snapshot is too short")
        stream.seek(file_size - SNAPSHOT_FOOTER_SIZE)
        footer = _read_exact(stream, SNAPSHOT_FOOTER_SIZE, "snapshot footer")
        if footer[: len(SNAPSHOT_FOOTER)] != SNAPSHOT_FOOTER:
            raise FormatError("invalid snapshot footer")
        digest = footer[len(SNAPSHOT_FOOTER) :]
    if header.get("format") != "rcsnap/1":
        raise FormatError("unsupported snapshot format")
    try:
        snapshot_id = str(header["snapshot_id"])
        base_seq = int(header["base_seq"])
        key_count = int(header["key_count"])
        value_size = int(header["value_size"])
    except (KeyError, TypeError, ValueError) as exc:
        raise FormatError("invalid snapshot header fields") from exc
    if not snapshot_id or base_seq < 0 or key_count < 0 or value_size <= 0:
        raise FormatError("invalid snapshot header values")
    return SnapshotInfo(
        path=path,
        snapshot_id=snapshot_id,
        base_seq=base_seq,
        key_count=key_count,
        value_size=value_size,
        data_offset=len(SNAPSHOT_MAGIC) + SNAPSHOT_HEADER.size + header_len,
        file_size=file_size,
        sha256=_sha256_file(path) if verify_file_hash else "",
        digest=digest,
    )


def iter_snapshot_records(info: SnapshotInfo) -> Iterator[tuple[bytes, bytes]]:
    content_hash = hashlib.sha256()
    count = 0
    data_end = info.file_size - SNAPSHOT_FOOTER_SIZE
    with info.path.open("rb") as stream:
        stream.seek(info.data_offset)
        while stream.tell() < data_end:
            header = _read_exact(stream, RECORD_HEADER.size, "snapshot record header")
            key_len, value_len = RECORD_HEADER.unpack(header)
            if key_len == 0 or value_len != info.value_size:
                raise FormatError("invalid snapshot record lengths")
            key = _read_exact(stream, key_len, "snapshot key")
            value = _read_exact(stream, value_len, "snapshot value")
            record = header + key + value
            content_hash.update(record)
            count += 1
            yield key, value
    if count != info.key_count:
        raise FormatError(f"snapshot contains {count} records, expected {info.key_count}")
    if content_hash.digest() != info.digest:
        raise FormatError("snapshot content checksum mismatch")


def load_snapshot(path: str | Path) -> tuple[dict[bytes, bytes], SnapshotInfo]:
    info = open_snapshot(path)
    rows: dict[bytes, bytes] = {}
    for key, value in iter_snapshot_records(info):
        if key in rows:
            raise FormatError(f"duplicate key in snapshot: {key!r}")
        rows[key] = value
    if len(rows) != info.key_count:
        raise FormatError("snapshot key count mismatch")
    return rows, info


def _encode_event(event: Event) -> bytes:
    value = event.value or b""
    return (
        EVENT_HEADER.pack(event.seq, event.op, len(event.key), len(value))
        + event.key
        + value
    )


def _decode_events(payload: bytes) -> tuple[Event, ...]:
    events: list[Event] = []
    offset = 0
    previous_seq = 0
    while offset < len(payload):
        if len(payload) - offset < EVENT_HEADER.size:
            raise FormatError("truncated WAL event header")
        seq, op, key_len, value_len = EVENT_HEADER.unpack_from(payload, offset)
        offset += EVENT_HEADER.size
        end = offset + key_len + value_len
        if key_len == 0 or end > len(payload):
            raise FormatError("invalid WAL event lengths")
        key = payload[offset : offset + key_len]
        offset += key_len
        value = payload[offset : offset + value_len] if value_len else None
        offset += value_len
        if seq <= previous_seq:
            raise FormatError("WAL event sequences must be strictly increasing")
        previous_seq = seq
        events.append(Event(seq=seq, op=op, key=key, value=value))
    return tuple(events)


class WalWriter:
    def __init__(
        self,
        path: str | Path,
        *,
        snapshot_id: str,
        snapshot_sha256: str,
        base_seq: int,
        compression_level: int = 6,
    ) -> None:
        self.path = Path(path)
        self.snapshot_id = snapshot_id
        self.snapshot_sha256 = snapshot_sha256
        self.base_seq = base_seq
        self.compression_level = compression_level
        self.path.parent.mkdir(parents=True, exist_ok=True)
        self._stream: BinaryIO | None = None
        self._frame_count = 0
        self._event_count = 0
        self._bytes_written = 0
        self._last_seq = 0
        self._header_offset = 0

    def __enter__(self) -> "WalWriter":
        header = {
            "format": "rcwal/1",
            "snapshot_id": self.snapshot_id,
            "snapshot_sha256": self.snapshot_sha256,
            "base_seq": self.base_seq,
            "compression": "deflate",
        }
        encoded = json.dumps(header, separators=(",", ":"), sort_keys=True).encode()
        prefix = WAL_MAGIC + SNAPSHOT_HEADER.pack(len(encoded)) + encoded
        self._stream = self.path.open("wb")
        self._stream.write(prefix)
        self._stream.flush()
        self._header_offset = self._stream.tell()
        self._bytes_written = len(prefix)
        return self

    @property
    def header_offset(self) -> int:
        return self._header_offset

    def append_frame(self, events: Iterable[Event]) -> WalFrame:
        if self._stream is None:
            raise RuntimeError("WAL writer is not open")
        batch = tuple(events)
        if not batch:
            raise ValueError("WAL frame cannot be empty")
        raw = b"".join(_encode_event(event) for event in batch)
        compressed = zlib.compress(raw, self.compression_level)
        header = FRAME_HEADER.pack(
            self._frame_count,
            len(batch),
            len(raw),
            len(compressed),
            batch[0].seq,
            batch[-1].seq,
        )
        offset_start = self._stream.tell()
        wire = (
            FRAME_MAGIC
            + header
            + hashlib.sha256(raw).digest()
            + compressed
        )
        self._stream.write(wire)
        self._stream.flush()
        self._frame_count += 1
        self._event_count += len(batch)
        self._bytes_written += len(wire)
        self._last_seq = batch[-1].seq
        return WalFrame(
            index=self._frame_count - 1,
            first_seq=batch[0].seq,
            last_seq=batch[-1].seq,
            events=batch,
            offset_start=offset_start,
            offset_end=offset_start + len(wire),
            wire_bytes=len(wire),
        )

    def close(self) -> WalInfo:
        if self._stream is None:
            raise RuntimeError("WAL writer is not open")
        if self._frame_count == 0:
            self._stream.close()
            self._stream = None
            raise ValueError("WAL must contain at least one frame")
        self._stream.flush()
        os.fsync(self._stream.fileno())
        self._stream.close()
        self._stream = None
        return WalInfo(
            path=self.path,
            snapshot_id=self.snapshot_id,
            snapshot_sha256=self.snapshot_sha256,
            base_seq=self.base_seq,
            header_offset=self._header_offset,
            file_size=self.path.stat().st_size,
            frame_count=self._frame_count,
            event_count=self._event_count,
            bytes_written=self._bytes_written,
            last_seq=self._last_seq,
        )

    def __exit__(self, exc_type, exc, traceback) -> None:
        if self._stream is not None:
            self._stream.close()
            self._stream = None


class WalReader:
    """Sequential WAL reader that can resume after an applied sequence."""

    def __init__(self, info: WalInfo) -> None:
        self.info = info

    def iter_frames(
        self,
        *,
        after_seq: int = 0,
        include_redelivery: bool = False,
    ) -> Iterator[WalFrame]:
        with self.info.path.open("rb") as stream:
            stream.seek(self.info.header_offset)
            while stream.tell() < self.info.file_size:
                offset_start = stream.tell()
                magic = _read_exact(stream, len(FRAME_MAGIC), "WAL frame magic")
                if magic != FRAME_MAGIC:
                    raise FormatError("invalid WAL frame magic")
                header = _read_exact(stream, FRAME_HEADER.size, "WAL frame header")
                index, count, raw_len, payload_len, first_seq, last_seq = (
                    FRAME_HEADER.unpack(header)
                )
                if count == 0 or first_seq <= 0 or last_seq < first_seq:
                    raise FormatError("invalid WAL frame header values")
                digest = _read_exact(stream, WAL_DIGEST_SIZE, "WAL frame digest")
                wire_bytes = (
                    len(FRAME_MAGIC)
                    + FRAME_HEADER.size
                    + WAL_DIGEST_SIZE
                    + payload_len
                )
                offset_end = offset_start + wire_bytes
                if last_seq <= after_seq and not include_redelivery:
                    if offset_end > self.info.file_size:
                        raise FormatError("truncated WAL frame payload")
                    stream.seek(offset_end)
                    continue
                compressed = _read_exact(stream, payload_len, "WAL frame payload")
                try:
                    raw = zlib.decompress(compressed)
                except zlib.error as exc:
                    raise FormatError("invalid compressed WAL frame") from exc
                if len(raw) != raw_len:
                    raise FormatError("WAL frame raw length mismatch")
                if hashlib.sha256(raw).digest() != digest:
                    raise FormatError("WAL frame checksum mismatch")
                events = _decode_events(raw)
                if len(events) != count:
                    raise FormatError("WAL frame event count mismatch")
                if events[0].seq != first_seq or events[-1].seq != last_seq:
                    raise FormatError("WAL frame sequence bounds mismatch")
                if not include_redelivery:
                    events = tuple(event for event in events if event.seq > after_seq)
                if not events:
                    continue
                yield WalFrame(
                    index=index,
                    first_seq=first_seq,
                    last_seq=last_seq,
                    events=events,
                    offset_start=offset_start,
                    offset_end=offset_end,
                    wire_bytes=wire_bytes,
                )


def write_wal(
    path: str | Path,
    batches: Iterable[Iterable[Event]],
    *,
    snapshot_id: str,
    snapshot_sha256: str,
    base_seq: int,
    compression_level: int = 6,
) -> WalInfo:
    with WalWriter(
        path,
        snapshot_id=snapshot_id,
        snapshot_sha256=snapshot_sha256,
        base_seq=base_seq,
        compression_level=compression_level,
    ) as writer:
        for batch in batches:
            writer.append_frame(batch)
        return writer.close()


def open_wal(
    path: str | Path,
    *,
    expected_snapshot_id: str | None = None,
    expected_snapshot_sha256: str | None = None,
    expected_base_seq: int | None = None,
) -> WalReader:
    path = Path(path)
    with path.open("rb") as stream:
        if _read_exact(stream, len(WAL_MAGIC), "WAL magic") != WAL_MAGIC:
            raise FormatError("invalid WAL magic")
        header_len = SNAPSHOT_HEADER.unpack(
            _read_exact(stream, SNAPSHOT_HEADER.size, "WAL header length")
        )[0]
        try:
            header = json.loads(
                _read_exact(stream, header_len, "WAL header").decode("utf-8")
            )
        except (UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise FormatError("invalid WAL header JSON") from exc
        header_offset = stream.tell()
    if header.get("format") != "rcwal/1":
        raise FormatError("unsupported WAL format")
    try:
        snapshot_id = str(header["snapshot_id"])
        snapshot_sha256 = str(header["snapshot_sha256"])
        base_seq = int(header["base_seq"])
    except (KeyError, TypeError, ValueError) as exc:
        raise FormatError("invalid WAL header fields") from exc
    try:
        valid_sha = len(snapshot_sha256) == 64 and len(bytes.fromhex(snapshot_sha256)) == 32
    except ValueError:
        valid_sha = False
    if not snapshot_id or not valid_sha or base_seq < 0:
        raise FormatError("invalid WAL header values")
    if expected_snapshot_id is not None and snapshot_id != expected_snapshot_id:
        raise SnapshotMismatch(
            f"WAL snapshot {snapshot_id!r} != pinned {expected_snapshot_id!r}"
        )
    if (
        expected_snapshot_sha256 is not None
        and snapshot_sha256 != expected_snapshot_sha256
    ):
        raise SnapshotMismatch("WAL snapshot checksum does not match pinned snapshot")
    if expected_base_seq is not None and base_seq != expected_base_seq:
        raise SnapshotMismatch(
            f"WAL base sequence {base_seq} != snapshot base {expected_base_seq}"
        )
    return WalReader(
        WalInfo(
            path=path,
            snapshot_id=snapshot_id,
            snapshot_sha256=snapshot_sha256,
            base_seq=base_seq,
            header_offset=header_offset,
            file_size=path.stat().st_size,
            frame_count=0,
            event_count=0,
            bytes_written=path.stat().st_size,
            last_seq=0,
        )
    )

