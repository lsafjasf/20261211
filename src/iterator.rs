use crate::store::Snapshot;
use crate::types::Segment;
use std::sync::Arc;

struct Cursor {
    segment: Arc<Segment>,
    index: usize,
    key: Option<Arc<[u8]>>,
}

impl Cursor {
    fn new(segment: Arc<Segment>) -> Self {
        let key = segment.entries.first().map(|entry| Arc::clone(&entry.key));
        Self {
            segment,
            index: 0,
            key,
        }
    }

    fn advance(&mut self) {
        self.index += 1;
        self.key = self
            .segment
            .entries
            .get(self.index)
            .map(|entry| Arc::clone(&entry.key));
    }

    fn visible(&self, snapshot_seq: u64) -> Option<(u64, Option<Arc<[u8]>>)> {
        let entry = self.segment.entries.get(self.index)?;
        for version in &entry.versions {
            if version.seq <= snapshot_seq {
                return Some((version.seq, version.value.clone()));
            }
        }
        None
    }
}

/// A lazy, ordered iterator over one immutable manifest.
///
/// It merges every level and emits each user key at most once. The snapshot
/// is pinned until iteration finishes, so concurrent writes, deletes, and
/// compaction cannot change its result.
pub struct SnapshotIter {
    snapshot: Option<Snapshot>,
    snapshot_seq: u64,
    cursors: Vec<Cursor>,
    done: bool,
}

impl SnapshotIter {
    pub(crate) fn new(snapshot: Snapshot) -> Self {
        let snapshot_seq = snapshot.seq();
        let mut cursors = Vec::new();
        for segment in snapshot
            .inner
            .manifest
            .levels
            .iter()
            .flatten()
            .filter(|segment| !segment.entries.is_empty())
        {
            cursors.push(Cursor::new(Arc::clone(segment)));
        }
        let done = cursors.is_empty();
        Self {
            snapshot: Some(snapshot),
            snapshot_seq,
            cursors,
            done,
        }
    }

    fn finish(&mut self) {
        self.done = true;
        self.cursors.clear();
        self.snapshot.take();
    }
}

impl Iterator for SnapshotIter {
    type Item = (Arc<[u8]>, Arc<[u8]>);

    fn next(&mut self) -> Option<Self::Item> {
        if self.done {
            return None;
        }
        if self
            .snapshot
            .as_ref()
            .is_none_or(|snapshot| snapshot.expired())
        {
            self.finish();
            return None;
        }

        loop {
            let mut next_key: Option<&Arc<[u8]>> = None;
            for cursor in &self.cursors {
                if let Some(key) = &cursor.key
                    && next_key.is_none_or(|current| key.as_ref() < current.as_ref())
                {
                    next_key = Some(key);
                }
            }
            let key = Arc::clone(next_key?);

            let mut best_seq = 0u64;
            let mut best_value: Option<Arc<[u8]>> = None;
            let mut has_visible_version = false;
            for cursor in &mut self.cursors {
                if cursor.key.as_deref() == Some(key.as_ref()) {
                    if let Some((seq, value)) = cursor.visible(self.snapshot_seq)
                        && (!has_visible_version || seq > best_seq)
                    {
                        best_seq = seq;
                        best_value = value;
                        has_visible_version = true;
                    }
                    cursor.advance();
                }
            }

            if self.cursors.iter().all(|cursor| cursor.key.is_none()) {
                self.finish();
            }
            if let Some(value) = best_value {
                return Some((key, value));
            }
            if self.done {
                return None;
            }
        }
    }
}
