"""Sparse index reader with multi-level page monotonicity checks and isolation."""

from .builder import UnsortedInputError, build
from .engine import KeyInFaultySegmentError, LookupOutcome, SparseIndexReader
from .index import (
    IndexChecksumError,
    IndexFormatError,
    IndexMonotonicityError,
    LeafEntry,
    load_index,
)
from .reader import Fault, ScanResult, scan_data_file

__all__ = [
    "build",
    "UnsortedInputError",
    "SparseIndexReader",
    "KeyInFaultySegmentError",
    "LookupOutcome",
    "LeafEntry",
    "IndexChecksumError",
    "IndexFormatError",
    "IndexMonotonicityError",
    "Fault",
    "ScanResult",
    "scan_data_file",
    "load_index",
]
