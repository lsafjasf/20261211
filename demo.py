"""End-to-end demo: healthy reads plus three localized fault scenarios."""

from __future__ import annotations

import os
import tempfile

from sparse_index import KeyInFaultySegmentError, SparseIndexReader, build
from sparse_index.reader import scan_data_file


def main() -> None:
    records = [
        (f"key{i:06d}".encode(), f"value{i}".encode()) for i in range(2_000)
    ]
    with tempfile.TemporaryDirectory() as directory:
        data_path = os.path.join(directory, "data.bin")
        index_path = os.path.join(directory, "index.bin")
        build(records, data_path, index_path, records_per_block=32)

        print("healthy lookup:",
              SparseIndexReader(data_path, index_path).get(records[123][0]).value)

        # Flip one payload byte inside block 10.
        reader = SparseIndexReader(data_path, index_path)
        target = reader.index.pages[0].leaf_entries[10].offset
        with open(data_path, "r+b") as handle:
            raw = bytearray(handle.read())
        raw[target + 40] ^= 0xFF
        with open(data_path, "wb") as handle:
            handle.write(raw)

        scan = scan_data_file(data_path)
        print("detected faults:",
              [(f.block_id, f.reason) for f in scan.faults])

        reader = SparseIndexReader(data_path, index_path)
        healthy = reader.get(records[0][0])
        print("neighbor block still served:", healthy.found, healthy.value)
        try:
            reader.get(records[330][0])
        except KeyInFaultySegmentError as exc:
            print("faulty block query rejected:", exc)
        print("quarantine written:",
              os.path.exists(data_path + ".quarantine.json"))


if __name__ == "__main__":
    main()
