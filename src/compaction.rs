use crate::store::{Manifest, Store};
use crate::types::{CompactionStats, Segment, SegmentEntry};
use std::sync::Arc;
use std::sync::atomic::Ordering;

impl Store {
    pub fn should_compact(&self) -> bool {
        let state = self
            .state
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        state.manifest.segment_count >= self.config.compaction_trigger_segments
    }

    /// Merge all immutable levels into one durable latest-version segment.
    ///
    /// The input manifest is read without holding the state lock. A new
    /// manifest is installed only at the end, after merging any L0 segments
    /// that were flushed while compaction was running.
    pub fn compact(&self, force: bool) -> CompactionStats {
        let _gate = self
            .compaction_gate
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        if !force && !self.should_compact() {
            return CompactionStats::default();
        }

        let source = {
            let state = self
                .state
                .lock()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            Arc::clone(&state.manifest)
        };
        let source_segments = flatten_segments(&source);
        if source_segments.is_empty() {
            return CompactionStats::default();
        }

        let input_bytes = source_segments.iter().map(|segment| segment.bytes).sum();
        let mut entries = collect_entries(&source_segments);
        entries.sort_unstable_by(|left, right| left.key.cmp(&right.key));

        let mut output_entries = Vec::new();
        let mut index = 0usize;
        while index < entries.len() {
            let key = Arc::clone(&entries[index].key);
            let mut latest_seq = 0u64;
            let mut latest_value = None;
            while index < entries.len() && entries[index].key == key {
                for version in &entries[index].versions {
                    if version.seq > latest_seq {
                        latest_seq = version.seq;
                        latest_value = version.value.clone();
                    }
                }
                index += 1;
            }
            if let Some(value) = latest_value {
                output_entries.push(SegmentEntry {
                    key,
                    versions: vec![crate::types::Version {
                        seq: latest_seq,
                        value: Some(value),
                    }],
                });
            }
        }

        let compacted = if output_entries.is_empty() {
            None
        } else {
            let id = source_segments
                .iter()
                .map(|segment| segment.id)
                .max()
                .unwrap_or(0)
                + 1;
            Some(Arc::new(Segment::new(id, output_entries)))
        };
        let output_bytes = compacted.as_ref().map_or(0, |segment| segment.bytes);
        let stats = CompactionStats {
            input_segments: source_segments.len(),
            output_segments: usize::from(compacted.is_some()),
            input_bytes,
            output_bytes,
            reclaimed_bytes: input_bytes.saturating_sub(output_bytes),
        };

        self.install_compaction(&source, compacted);
        if stats.input_segments > 0 {
            self.compaction_runs.fetch_add(1, Ordering::Relaxed);
            self.compacted_bytes
                .fetch_add(stats.input_bytes as u64, Ordering::Relaxed);
            self.reclaimed_bytes
                .fetch_add(stats.reclaimed_bytes as u64, Ordering::Relaxed);
        }
        stats
    }

    pub fn compact_now(&self) -> CompactionStats {
        self.compact(true)
    }

    fn install_compaction(&self, source: &Manifest, compacted: Option<Arc<Segment>>) {
        let mut state = self
            .state
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        let current = Arc::clone(&state.manifest);

        let source_max_id = flatten_segments(source)
            .iter()
            .map(|segment| segment.id)
            .max()
            .unwrap_or(0);
        let newer_l0: Vec<_> = current
            .levels
            .first()
            .into_iter()
            .flatten()
            .filter(|segment| segment.id > source_max_id)
            .cloned()
            .collect();

        let mut levels = vec![newer_l0];
        if let Some(segment) = compacted {
            let segment = Arc::new(Segment {
                id: state.next_segment_id,
                entries: segment.entries.clone(),
                bytes: segment.bytes,
            });
            state.next_segment_id += 1;
            levels.push(vec![segment]);
        }
        let segment_count = levels.iter().map(Vec::len).sum();
        let entry_count = levels
            .iter()
            .flatten()
            .map(|segment| segment.entries.len())
            .sum();
        let bytes = levels.iter().flatten().map(|segment| segment.bytes).sum();

        state.generation += 1;
        state.manifest = Arc::new(Manifest {
            generation: state.generation,
            seq: current.seq,
            levels,
            segment_count,
            entry_count,
            bytes,
        });
    }
}

fn flatten_segments(manifest: &Manifest) -> Vec<Arc<Segment>> {
    manifest.levels.iter().flatten().cloned().collect()
}

fn collect_entries(segments: &[Arc<Segment>]) -> Vec<&SegmentEntry> {
    segments
        .iter()
        .flat_map(|segment| segment.entries.iter())
        .collect()
}

pub(crate) fn live_rows(manifest: &Manifest) -> usize {
    let segments = flatten_segments(manifest);
    let mut entries = collect_entries(&segments);
    entries.sort_unstable_by(|left, right| left.key.cmp(&right.key));

    let mut rows = 0usize;
    let mut index = 0usize;
    while index < entries.len() {
        let key = &entries[index].key;
        let mut latest_seq = 0u64;
        let mut latest_value = None;
        while index < entries.len() && &entries[index].key == key {
            for version in &entries[index].versions {
                if version.seq > latest_seq {
                    latest_seq = version.seq;
                    latest_value = version.value.as_ref();
                }
            }
            index += 1;
        }
        rows += usize::from(latest_value.is_some());
    }
    rows
}
