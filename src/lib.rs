//! MVCC version storage with long-lived, cross-level snapshot iterators.
//!
//! The store keeps immutable segments and publishes a new manifest after each
//! flush or compaction. An iterator pins one manifest for its whole lifetime,
//! so writes, deletes, and background compaction never wait for the iterator.

mod compaction;
mod iterator;
mod store;
mod types;

pub use iterator::SnapshotIter;
pub use store::{Config, Snapshot, Store, WriteBatch};
pub use types::{CompactionStats, MAX_SNAPSHOT_TTL, SnapshotStats, StoreStats};
