"""Streaming merge iterator with batched cancellation checks."""

from __future__ import annotations

import heapq
from collections.abc import Iterable, Iterator

from .records import Record
from .sst import SSTable
from .token import CancellationToken


def _checked(token: CancellationToken, check_every: int, count: int) -> None:
    if (check_every <= 1 or count % check_every == 0) and token.is_cancelled:
        token.throw_if_cancelled()


def merge_records(
    tables: Iterable[SSTable],
    token: CancellationToken,
    *,
    check_every: int = 256,
    drop_tombstones: bool = False,
) -> Iterator[Record]:
    """Merge sorted SSTables and emit only the newest record per key."""

    iterators = [table.iter_records() for table in tables]
    heap: list[tuple[str, int, int, int, Record]] = []
    serial = 0
    consumed = 0

    token.throw_if_cancelled()
    for table_index, iterator in enumerate(iterators):
        try:
            record = next(iterator)
        except StopIteration:
            continue
        heapq.heappush(
            heap,
            (record.key, -record.seq, table_index, serial, record),
        )
        serial += 1

    while heap:
        key, _, table_index, _, newest = heapq.heappop(heap)
        consumed += 1
        _checked(token, check_every, consumed)

        try:
            following = next(iterators[table_index])
        except StopIteration:
            pass
        else:
            heapq.heappush(
                heap,
                (following.key, -following.seq, table_index, serial, following),
            )
            serial += 1

        while heap and heap[0][0] == key:
            _, _, duplicate_table, _, _ = heapq.heappop(heap)
            consumed += 1
            _checked(token, check_every, consumed)
            try:
                following = next(iterators[duplicate_table])
            except StopIteration:
                continue
            heapq.heappush(
                heap,
                (
                    following.key,
                    -following.seq,
                    duplicate_table,
                    serial,
                    following,
                ),
            )
            serial += 1

        if newest.deleted and drop_tombstones:
            continue
        yield newest
