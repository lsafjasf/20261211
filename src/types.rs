use std::sync::Arc;
use std::time::Duration;

/// Hard upper bound for a snapshot lease. Older versions are no longer
/// guaranteed to be retained after this duration.
pub const MAX_SNAPSHOT_TTL: Duration = Duration::from_secs(10 * 60);

#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct Version {
    pub seq: u64,
    pub value: Option<Arc<[u8]>>,
}

#[derive(Clone, Debug)]
pub(crate) struct SegmentEntry {
    pub key: Arc<[u8]>,
    /// Newest version first. A `None` value is a tombstone.
    pub versions: Vec<Version>,
}

#[derive(Debug)]
pub(crate) struct Segment {
    pub id: u64,
    pub entries: Vec<SegmentEntry>,
    pub bytes: usize,
}

impl Segment {
    pub(crate) fn new(id: u64, entries: Vec<SegmentEntry>) -> Self {
        let payload_bytes: usize = entries
            .iter()
            .map(|entry| {
                entry.key.len()
                    + entry
                        .versions
                        .iter()
                        .map(|version| {
                            std::mem::size_of::<Version>()
                                + version.value.as_ref().map_or(0, |value| value.len())
                        })
                        .sum::<usize>()
            })
            .sum();
        let overhead = entries.len() * std::mem::size_of::<SegmentEntry>();
        Self {
            id,
            entries,
            bytes: payload_bytes + overhead,
        }
    }
}

#[derive(Clone, Debug, Default)]
pub struct StoreStats {
    pub generation: u64,
    pub sequence: u64,
    pub segments: usize,
    pub levels: usize,
    pub live_rows: usize,
    pub retained_bytes: usize,
    pub active_snapshots: usize,
    pub compactions: u64,
    pub compacted_bytes: u64,
    pub reclaimed_bytes: u64,
}

#[derive(Clone, Debug, Default)]
pub struct SnapshotStats {
    pub sequence: u64,
    pub rows: usize,
    pub expired: bool,
}

#[derive(Clone, Debug, Default)]
pub struct CompactionStats {
    pub input_segments: usize,
    pub output_segments: usize,
    pub input_bytes: usize,
    pub output_bytes: usize,
    pub reclaimed_bytes: usize,
}

impl CompactionStats {
    pub fn reduction_percent(&self) -> f64 {
        if self.input_bytes == 0 {
            return 0.0;
        }
        100.0 * self.reclaimed_bytes as f64 / self.input_bytes as f64
    }
}
