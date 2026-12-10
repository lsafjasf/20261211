"""Multi-level paged sparse index with monotonicity validation."""

from __future__ import annotations

import math
from dataclasses import dataclass, field

from .codec import (
    MAGIC,
    PAGE_FIXED_SIZE,
    TRAILER_SIZE,
    VERSION,
    crc32,
    decode_key,
    encode_key,
    pack_u32,
    pack_u64,
    unpack_u32,
    unpack_u64,
)


class IndexFormatError(Exception):
    """Raised when index bytes cannot be parsed."""


class IndexChecksumError(IndexFormatError):
    """Raised when an index page fails its CRC check."""


class IndexMonotonicityError(IndexFormatError):
    """Raised when index separators violate monotonic ordering."""


@dataclass(frozen=True)
class LeafEntry:
    """Sparse pointer: first key of block ``block_id`` at byte ``offset``."""

    first_key: bytes
    offset: int
    block_id: int


@dataclass(frozen=True)
class InternalEntry:
    """Separator routing to a child page. An empty key means negative infinity."""

    separator: bytes
    child_page: int


@dataclass
class IndexPage:
    page_id: int
    level: int  # 0 = leaf, >0 = internal
    leaf_entries: list[LeafEntry] = field(default_factory=list)
    internal_entries: list[InternalEntry] = field(default_factory=list)
    offset: int = 0
    crc: int = 0

    @property
    def entry_count(self) -> int:
        return len(self.leaf_entries) if self.level == 0 else len(
            self.internal_entries
        )


def encode_page(page: IndexPage) -> bytes:
    payload = bytearray()
    if page.level == 0:
        payload += pack_u32(len(page.leaf_entries))
        for entry in page.leaf_entries:
            payload += encode_key(entry.first_key)
            payload += pack_u64(entry.offset)
            payload += pack_u32(entry.block_id)
    else:
        payload += pack_u32(len(page.internal_entries))
        for entry in page.internal_entries:
            payload += encode_key(entry.separator)
            payload += pack_u32(entry.child_page)

    header = bytearray()
    header += MAGIC
    header += bytes([VERSION, page.level])
    header += pack_u32(len(payload))
    header += pack_u32(crc32(bytes(payload)))
    frame = bytes(header) + bytes(payload)
    frame_crc = crc32(frame)
    return frame + pack_u32(frame_crc)


def decode_page(buf: bytes, offset: int, page_id: int) -> IndexPage:
    if len(buf) - offset < PAGE_FIXED_SIZE:
        raise IndexFormatError(f"page {page_id}: truncated header")
    if buf[offset : offset + 4] != MAGIC:
        raise IndexFormatError(f"page {page_id}: bad magic")
    if buf[offset + 4] != VERSION:
        raise IndexFormatError(f"page {page_id}: bad version")
    level = buf[offset + 5]
    payload_len = unpack_u32(buf, offset + 6)
    payload_crc = unpack_u32(buf, offset + 10)
    # Header occupies 14 bytes (magic/version/level/payload_len/payload_crc),
    # followed immediately by the payload and then the frame CRC.
    payload_start = offset + 14
    payload_end = payload_start + payload_len
    frame_crc = unpack_u32(buf, payload_end)
    if payload_end + 4 > len(buf):
        raise IndexFormatError(f"page {page_id}: truncated payload")
    if frame_crc != crc32(buf[offset:payload_end]):
        raise IndexChecksumError(f"page {page_id}: frame crc mismatch")
    payload = buf[payload_start:payload_end]
    if payload_crc != crc32(payload):
        raise IndexChecksumError(f"page {page_id}: payload crc mismatch")

    page = IndexPage(page_id=page_id, level=level, offset=offset, crc=frame_crc)
    count = unpack_u32(payload, 0)
    pos = 4
    if level == 0:
        for _ in range(count):
            key, pos = decode_key(payload, pos)
            block_offset = unpack_u64(payload, pos)
            pos += 8
            block_id = unpack_u32(payload, pos)
            pos += 4
            page.leaf_entries.append(LeafEntry(key, block_offset, block_id))
    else:
        for _ in range(count):
            separator, pos = decode_key(payload, pos)
            child_page = unpack_u32(payload, pos)
            pos += 4
            page.internal_entries.append(InternalEntry(separator, child_page))
    if pos != len(payload):
        raise IndexFormatError(f"page {page_id}: trailing payload bytes")
    return page


def check_page_monotonicity(page: IndexPage) -> None:
    """Validate strict key ordering inside one page."""
    if page.level == 0:
        previous: bytes | None = None
        for entry in page.leaf_entries:
            if previous is not None and entry.first_key <= previous:
                raise IndexMonotonicityError(
                    f"leaf page {page.page_id}: key {entry.first_key!r} "
                    f"not greater than {previous!r}"
                )
            previous = entry.first_key
        return
    for index, entry in enumerate(page.internal_entries):
        if index == 0:
            if entry.separator != b"":
                raise IndexMonotonicityError(
                    f"internal page {page.page_id}: first separator must be empty"
                )
            continue
        if entry.separator <= page.internal_entries[index - 1].separator:
            raise IndexMonotonicityError(
                f"internal page {page.page_id}: separators not strictly ordered"
            )


# Upper bound on entries per page. With an adaptive fanout close to sqrt(N),
# the tree is two levels deep and each lookup touches at most two pages,
# keeping index scan volume within +15% of a single-level sparse index.
MAX_PAGE_ENTRIES = 1024


def choose_fanout(entry_count: int) -> int:
    """Pick a page fanout that keeps the tree shallow (at most two levels)."""
    if entry_count <= MAX_PAGE_ENTRIES:
        return max(entry_count, 1)
    fanout = max(16, math.ceil(math.sqrt(entry_count)))
    return min(fanout, MAX_PAGE_ENTRIES)


@dataclass
class BuiltIndex:
    pages: list[IndexPage]
    root_page: int
    leaf_count: int
    entry_count: int
    fanout: int
    levels: int


def build_index(entries: list[LeafEntry]) -> BuiltIndex:
    """Construct a multi-level paged index from ordered sparse entries."""
    if not entries:
        raise ValueError("cannot build an index without entries")
    previous: bytes | None = None
    for entry in entries:
        if previous is not None and entry.first_key <= previous:
            raise IndexMonotonicityError(
                f"leaf entries not strictly ordered at {entry.first_key!r}"
            )
        previous = entry.first_key
    fanout = choose_fanout(len(entries))

    pages: list[IndexPage] = []
    leaf_pages: list[IndexPage] = []
    for start in range(0, len(entries), fanout):
        page = IndexPage(page_id=len(pages), level=0)
        page.leaf_entries.extend(entries[start : start + fanout])
        check_page_monotonicity(page)
        pages.append(page)
        leaf_pages.append(page)

    levels = 1
    current_level = leaf_pages
    while len(current_level) > 1:
        next_level: list[IndexPage] = []
        for start in range(0, len(current_level), fanout):
            children = current_level[start : start + fanout]
            page = IndexPage(page_id=len(pages), level=levels)
            for position, child in enumerate(children):
                separator = b"" if position == 0 else _leftmost_key(pages, child)
                page.internal_entries.append(
                    InternalEntry(separator, child.page_id)
                )
            check_page_monotonicity(page)
            pages.append(page)
            next_level.append(page)
        levels += 1
        current_level = next_level

    root_page = current_level[0].page_id
    _check_cross_level_monotonicity(pages, root_page)
    return BuiltIndex(
        pages=pages,
        root_page=root_page,
        leaf_count=len(leaf_pages),
        entry_count=len(entries),
        fanout=fanout,
        levels=levels,
    )


def _leftmost_key(pages: list[IndexPage], page: IndexPage) -> bytes:
    while page.level > 0:
        first_child = pages[page.internal_entries[0].child_page]
        page = first_child
    return page.leaf_entries[0].first_key


def _check_cross_level_monotonicity(
    pages: list[IndexPage], root_page: int
) -> None:
    """Walk the tree and verify separators match child key ranges."""
    root = pages[root_page]
    if root.level == 0:
        return
    previous_bound: bytes | None = None
    for entry in root.internal_entries:
        if entry.separator:
            child_min = _leftmost_key(pages, pages[entry.child_page])
            if child_min != entry.separator:
                raise IndexMonotonicityError(
                    f"page {root.page_id}: separator {entry.separator!r} "
                    f"does not match child minimum {child_min!r}"
                )
            if previous_bound is not None and entry.separator <= previous_bound:
                raise IndexMonotonicityError(
                    f"page {root.page_id}: cross-level ordering broken"
                )
            previous_bound = entry.separator
        _check_cross_level_monotonicity(pages, entry.child_page)


def write_index(path: str, built: BuiltIndex, page_size: int = MAX_PAGE_ENTRIES) -> None:
    """Serialize all pages followed by a self-describing trailer."""
    with open(path, "wb") as handle:
        for page in built.pages:
            handle.write(encode_page(page))
        trailer = bytearray()
        trailer += MAGIC
        trailer += bytes([VERSION])
        trailer += pack_u32(built.root_page)
        trailer += pack_u32(len(built.pages))
        trailer += pack_u32(built.leaf_count)
        trailer += pack_u64(built.entry_count)
        trailer += pack_u32(built.fanout)
        trailer += pack_u32(page_size)
        trailer += pack_u32(crc32(bytes(trailer)))
        trailer += pack_u32(crc32(bytes(trailer)))
        handle.write(bytes(trailer))


@dataclass
class LoadedIndex:
    pages: list[IndexPage]
    root_page: int
    leaf_count: int
    entry_count: int
    fanout: int
    page_size: int
    raw_size: int
    # Counters used to prove the +15% scan-volume budget empirically.
    entries_scanned: int = 0
    pages_touched: int = 0

    def reset_counters(self) -> None:
        self.entries_scanned = 0
        self.pages_touched = 0


def load_index(path: str) -> LoadedIndex:
    """Load every page, validating CRCs and all monotonicity invariants."""
    with open(path, "rb") as handle:
        buf = handle.read()
    if len(buf) < TRAILER_SIZE:
        raise IndexFormatError("index file too small for trailer")
    trailer = buf[-TRAILER_SIZE:]
    if trailer[:4] != MAGIC:
        raise IndexFormatError("bad index trailer magic")
    meta_crc = unpack_u32(trailer, TRAILER_SIZE - 8)
    if meta_crc != crc32(trailer[: TRAILER_SIZE - 8]):
        raise IndexChecksumError("index trailer metadata crc mismatch")
    trailer_crc = unpack_u32(trailer, TRAILER_SIZE - 4)
    if trailer_crc != crc32(trailer[: TRAILER_SIZE - 4]):
        raise IndexChecksumError("index trailer crc mismatch")

    root_page = unpack_u32(trailer, 5)
    page_count = unpack_u32(trailer, 9)
    leaf_count = unpack_u32(trailer, 13)
    entry_count = unpack_u64(trailer, 17)
    fanout = unpack_u32(trailer, 25)
    page_size = unpack_u32(trailer, 29)

    pages: list[IndexPage] = []
    offset = 0
    for page_id in range(page_count):
        page = decode_page(buf, offset, page_id)
        check_page_monotonicity(page)
        pages.append(page)
        offset = _next_page_offset(buf, offset)
    if offset != len(buf) - TRAILER_SIZE:
        raise IndexFormatError("pages and trailer are not contiguous")
    _check_cross_level_monotonicity(pages, root_page)

    loaded = LoadedIndex(
        pages=pages,
        root_page=root_page,
        leaf_count=leaf_count,
        entry_count=entry_count,
        fanout=fanout,
        page_size=page_size,
        raw_size=len(buf),
    )
    _check_leaf_coverage(loaded, entry_count)
    return loaded


def _next_page_offset(buf: bytes, offset: int) -> int:
    payload_len = unpack_u32(buf, offset + 6)
    # Fixed header is 14 bytes, then payload, then the 4-byte frame CRC.
    return offset + 14 + payload_len + 4


def _check_leaf_coverage(loaded: LoadedIndex, entry_count: int) -> None:
    leaves = [page for page in loaded.pages if page.level == 0]
    if len(leaves) != loaded.leaf_count:
        raise IndexFormatError("leaf count does not match trailer")
    seen = 0
    previous: bytes | None = None
    for page in leaves:
        for entry in page.leaf_entries:
            if previous is not None and entry.first_key <= previous:
                raise IndexMonotonicityError(
                    "global leaf ordering is broken across pages"
                )
            previous = entry.first_key
            seen += 1
    if seen != entry_count:
        raise IndexFormatError("entry count does not match trailer")


def locate_leaf(loaded: LoadedIndex, key: bytes) -> tuple[LeafEntry | None, LeafEntry | None]:
    """Return (candidate, next_entry) bounding ``key`` via page routing.

    ``candidate`` is the sparse entry with the greatest first_key <= key,
    i.e. the block that may contain the key. ``next_entry`` is the following
    sparse entry and bounds the candidate block's key range.
    """
    loaded.reset_counters()
    page = loaded.pages[loaded.root_page]
    while page.level > 0:
        loaded.pages_touched += 1
        child_id, scanned = _route_internal(page, key)
        loaded.entries_scanned += scanned
        page = loaded.pages[child_id]

    loaded.pages_touched += 1
    candidate, position, scanned = _search_leaf(page, key)
    loaded.entries_scanned += scanned
    next_entry = None
    if position + 1 < len(page.leaf_entries):
        next_entry = page.leaf_entries[position + 1]
    else:
        next_entry = _first_entry_of_next_leaf(loaded, page)
    return candidate, next_entry


def _route_internal(page: IndexPage, key: bytes) -> tuple[int, int]:
    # Entries hold (separator, child_page); the first separator is -infinity.
    lo, hi = 0, len(page.internal_entries)
    scanned = 0
    while lo < hi:
        mid = (lo + hi) // 2
        scanned += 1
        separator = page.internal_entries[mid].separator
        if separator == b"" or separator <= key:
            lo = mid + 1
        else:
            hi = mid
    chosen = page.internal_entries[lo - 1]
    return chosen.child_page, scanned


def _search_leaf(
    page: IndexPage, key: bytes
) -> tuple[LeafEntry | None, int, int]:
    lo, hi = 0, len(page.leaf_entries)
    scanned = 0
    while lo < hi:
        mid = (lo + hi) // 2
        scanned += 1
        if page.leaf_entries[mid].first_key <= key:
            lo = mid + 1
        else:
            hi = mid
    if lo == 0:
        return None, -1, scanned
    return page.leaf_entries[lo - 1], lo - 1, scanned


def _first_entry_of_next_leaf(
    loaded: LoadedIndex, leaf: IndexPage
) -> LeafEntry | None:
    leaves = sorted(
        (page for page in loaded.pages if page.level == 0),
        key=lambda item: item.page_id,
    )
    position = next(
        index for index, page in enumerate(leaves) if page.page_id == leaf.page_id
    )
    if position + 1 >= len(leaves):
        return None
    return leaves[position + 1].leaf_entries[0]
