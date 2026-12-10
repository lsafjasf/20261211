use crate::compaction;
use crate::iterator::SnapshotIter;
use crate::types::{MAX_SNAPSHOT_TTL, Segment, SegmentEntry, SnapshotStats, StoreStats, Version};
use std::collections::{BTreeMap, HashMap};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Condvar, Mutex, MutexGuard, Weak};
use std::time::{Duration, Instant};

pub(crate) struct Manifest {
    pub generation: u64,
    pub seq: u64,
    pub levels: Vec<Vec<Arc<Segment>>>,
    pub segment_count: usize,
    pub entry_count: usize,
    pub bytes: usize,
}

impl Manifest {
    fn empty() -> Self {
        Self {
            generation: 0,
            seq: 0,
            levels: vec![Vec::new()],
            segment_count: 0,
            entry_count: 0,
            bytes: 0,
        }
    }

    fn with_segment(&self, segment: Arc<Segment>, generation: u64, seq: u64) -> Self {
        let mut levels = self.levels.clone();
        if levels.is_empty() {
            levels.push(Vec::new());
        }
        levels[0].push(Arc::clone(&segment));
        Self {
            generation,
            seq,
            segment_count: self.segment_count + 1,
            entry_count: self.entry_count + segment.entries.len(),
            bytes: self.bytes + segment.bytes,
            levels,
        }
    }
}

pub(crate) struct State {
    pub(crate) manifest: Arc<Manifest>,
    active: BTreeMap<Arc<[u8]>, Vec<Version>>,
    active_versions: usize,
    active_bytes: usize,
    next_seq: u64,
    pub(crate) next_segment_id: u64,
    next_snapshot_id: u64,
    pub(crate) generation: u64,
}

struct SnapshotRecord {
    deadline: Instant,
}

struct Registry {
    records: Mutex<HashMap<u64, SnapshotRecord>>,
}

impl Registry {
    fn new() -> Self {
        Self {
            records: Mutex::new(HashMap::new()),
        }
    }

    fn register(&self, id: u64, deadline: Instant) {
        self.records
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
            .insert(id, SnapshotRecord { deadline });
    }

    fn unregister(&self, id: u64) {
        self.records
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
            .remove(&id);
    }

    fn active_count(&self) -> usize {
        let now = Instant::now();
        self.records
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
            .values()
            .filter(|record| record.deadline > now)
            .count()
    }

    fn reap_expired(&self) -> usize {
        let now = Instant::now();
        let mut records = self
            .records
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        let before = records.len();
        records.retain(|_, record| record.deadline > now);
        before - records.len()
    }
}

#[derive(Default)]
struct WorkerState {
    shutdown: bool,
}

/// Shared handle to an MVCC version store.
pub struct Store {
    pub(crate) config: Config,
    pub(crate) state: Mutex<State>,
    registry: Arc<Registry>,
    worker: (Mutex<WorkerState>, Condvar),
    pub(crate) compaction_gate: Mutex<()>,
    pub(crate) compaction_runs: AtomicU64,
    pub(crate) compacted_bytes: AtomicU64,
    pub(crate) reclaimed_bytes: AtomicU64,
}

impl Store {
    pub fn open(config: Config) -> Arc<Self> {
        let config = config.normalized();
        let store = Arc::new(Self {
            config,
            state: Mutex::new(State {
                manifest: Arc::new(Manifest::empty()),
                active: BTreeMap::new(),
                active_versions: 0,
                active_bytes: 0,
                next_seq: 0,
                next_segment_id: 1,
                next_snapshot_id: 1,
                generation: 0,
            }),
            registry: Arc::new(Registry::new()),
            worker: (Mutex::new(WorkerState::default()), Condvar::new()),
            compaction_gate: Mutex::new(()),
            compaction_runs: AtomicU64::new(0),
            compacted_bytes: AtomicU64::new(0),
            reclaimed_bytes: AtomicU64::new(0),
        });
        if store.config.background_compaction {
            spawn_background(Arc::downgrade(&store));
        }
        store
    }

    pub fn new(config: Config) -> Arc<Self> {
        Self::open(config)
    }

    pub fn config(&self) -> &Config {
        &self.config
    }

    pub fn put(&self, key: impl AsRef<[u8]>, value: impl AsRef<[u8]>) -> u64 {
        let mut batch = WriteBatch::default();
        batch.put(key, value);
        self.write_batch(batch)
    }

    pub fn delete(&self, key: impl AsRef<[u8]>) -> u64 {
        let mut batch = WriteBatch::default();
        batch.delete(key);
        self.write_batch(batch)
    }

    pub fn write_batch(&self, batch: WriteBatch) -> u64 {
        if batch.is_empty() {
            return self.lock_state().next_seq;
        }

        let mut state = self.lock_state();
        for op in batch.ops {
            state.next_seq += 1;
            let seq = state.next_seq;
            let (key, value) = match op {
                WriteOp::Put(key, value) => (key, Some(Arc::<[u8]>::from(value))),
                WriteOp::Delete(key) => (key, None),
            };
            let key: Arc<[u8]> = match state.active.get_key_value(key.as_slice()) {
                Some((existing, _)) => Arc::clone(existing),
                None => Arc::from(key),
            };
            state.active_bytes += key.len() + std::mem::size_of::<Version>();
            state.active_bytes += value.as_ref().map_or(0, |value| value.len());
            state
                .active
                .entry(key)
                .or_default()
                .push(Version { seq, value });
            state.active_versions += 1;
        }

        if state.active_versions >= self.config.flush_entries {
            self.seal_active(&mut state);
        }
        state.next_seq
    }

    /// Freeze the mutable write buffer into an immutable L0 segment.
    pub fn flush(&self) {
        let mut state = self.lock_state();
        self.seal_active(&mut state);
    }

    fn seal_active(&self, state: &mut State) {
        if state.active.is_empty() {
            return;
        }
        let active = std::mem::take(&mut state.active);
        let entries = active
            .into_iter()
            .map(|(key, mut versions)| {
                versions.reverse();
                SegmentEntry { key, versions }
            })
            .collect();
        let segment = Arc::new(Segment::new(state.next_segment_id, entries));
        state.next_segment_id += 1;
        state.generation += 1;
        let generation = state.generation;
        let seq = state.next_seq;
        state.manifest = Arc::new(state.manifest.with_segment(segment, generation, seq));
        state.active_versions = 0;
        state.active_bytes = 0;
        self.notify_worker();
    }

    fn lock_state(&self) -> MutexGuard<'_, State> {
        self.state
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
    }

    pub fn snapshot(&self) -> Snapshot {
        let mut state = self.lock_state();
        self.seal_active(&mut state);

        let id = state.next_snapshot_id;
        state.next_snapshot_id += 1;
        let created = Instant::now();
        let ttl = self.config.snapshot_ttl.min(MAX_SNAPSHOT_TTL);
        let deadline = created + ttl;
        let seq = state.manifest.seq;
        let manifest = Arc::clone(&state.manifest);
        self.registry.register(id, deadline);
        Snapshot {
            inner: Arc::new(SnapshotInner {
                id,
                seq,
                deadline,
                manifest,
                registry: Arc::clone(&self.registry),
            }),
        }
    }

    pub fn snapshot_stats(&self) -> SnapshotStats {
        let snapshot = self.snapshot();
        let mut rows = 0usize;
        let expired = snapshot.expired();
        let sequence = snapshot.seq();
        for _ in snapshot.iter() {
            rows += 1;
        }
        SnapshotStats {
            sequence,
            rows,
            expired,
        }
    }

    pub fn stats(&self) -> StoreStats {
        let (manifest, active_bytes, sequence) = {
            let state = self.lock_state();
            (
                Arc::clone(&state.manifest),
                state.active_bytes,
                state.next_seq,
            )
        };
        StoreStats {
            generation: manifest.generation,
            sequence,
            segments: manifest.segment_count,
            levels: manifest.levels.len(),
            live_rows: compaction::live_rows(&manifest),
            retained_bytes: manifest.bytes + active_bytes,
            active_snapshots: self.registry.active_count(),
            compactions: self.compaction_runs.load(Ordering::Relaxed),
            compacted_bytes: self.compacted_bytes.load(Ordering::Relaxed),
            reclaimed_bytes: self.reclaimed_bytes.load(Ordering::Relaxed),
        }
    }

    /// Remove expired leases from the active-snapshot accounting.
    pub fn maintain(&self) -> usize {
        self.registry.reap_expired()
    }

    pub fn scan(&self) -> SnapshotIter {
        self.snapshot().iter()
    }

    pub fn shutdown(&self) {
        let mut worker = self
            .worker
            .0
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        worker.shutdown = true;
        self.worker.1.notify_all();
    }

    pub(crate) fn notify_worker(&self) {
        self.worker.1.notify_one();
    }
}

impl Drop for Store {
    fn drop(&mut self) {
        let mut worker = self
            .worker
            .0
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        worker.shutdown = true;
        self.worker.1.notify_all();
    }
}

fn spawn_background(store: Weak<Store>) {
    std::thread::spawn(move || {
        loop {
            let Some(store) = store.upgrade() else {
                return;
            };
            if store
                .worker
                .0
                .lock()
                .unwrap_or_else(|poisoned| poisoned.into_inner())
                .shutdown
            {
                return;
            }
            if store.should_compact() {
                let _ = store.compact(false);
                continue;
            }
            let (lock, condvar) = &store.worker;
            let guard = lock.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
            if guard.shutdown {
                return;
            }
            let guard = condvar
                .wait_timeout(guard, Duration::from_secs(5))
                .unwrap_or_else(|poisoned| poisoned.into_inner())
                .0;
            if guard.shutdown {
                return;
            }
            drop(guard);
        }
    });
}

/// Runtime settings. An invalid zero-sized flush threshold is normalized to 1.
#[derive(Clone, Debug)]
pub struct Config {
    pub flush_entries: usize,
    pub compaction_trigger_segments: usize,
    pub snapshot_ttl: Duration,
    pub background_compaction: bool,
}

impl Default for Config {
    fn default() -> Self {
        Self {
            flush_entries: 16_384,
            compaction_trigger_segments: 4,
            snapshot_ttl: MAX_SNAPSHOT_TTL,
            background_compaction: true,
        }
    }
}

impl Config {
    pub fn normalized(mut self) -> Self {
        self.flush_entries = self.flush_entries.max(1);
        self.compaction_trigger_segments = self.compaction_trigger_segments.max(2);
        self.snapshot_ttl = self.snapshot_ttl.min(MAX_SNAPSHOT_TTL);
        self
    }
}

/// A handle to a point-in-time view. Iterators created from it always observe
/// the same manifest, even while writes and compaction continue.
#[derive(Clone)]
pub struct Snapshot {
    pub(crate) inner: Arc<SnapshotInner>,
}

pub(crate) struct SnapshotInner {
    pub(crate) id: u64,
    pub(crate) seq: u64,
    pub(crate) deadline: Instant,
    pub(crate) manifest: Arc<Manifest>,
    registry: Arc<Registry>,
}

impl Snapshot {
    pub fn seq(&self) -> u64 {
        self.inner.seq
    }

    pub fn expired(&self) -> bool {
        Instant::now() >= self.inner.deadline
    }

    pub fn remaining(&self) -> Duration {
        self.inner
            .deadline
            .saturating_duration_since(Instant::now())
    }

    pub fn rows(&self) -> usize {
        compaction::live_rows(&self.inner.manifest)
    }

    pub fn iter(&self) -> SnapshotIter {
        SnapshotIter::new(self.clone())
    }
}

impl Drop for SnapshotInner {
    fn drop(&mut self) {
        self.registry.unregister(self.id);
    }
}

impl IntoIterator for Snapshot {
    type Item = (Arc<[u8]>, Arc<[u8]>);
    type IntoIter = SnapshotIter;

    fn into_iter(self) -> Self::IntoIter {
        SnapshotIter::new(self)
    }
}

#[derive(Clone, Debug)]
enum WriteOp {
    Put(Vec<u8>, Vec<u8>),
    Delete(Vec<u8>),
}

/// A batch is installed under one lock: a concurrent snapshot sees all of its
/// operations or none of them.
#[derive(Clone, Debug, Default)]
pub struct WriteBatch {
    ops: Vec<WriteOp>,
}

impl WriteBatch {
    pub fn put(&mut self, key: impl AsRef<[u8]>, value: impl AsRef<[u8]>) {
        self.ops
            .push(WriteOp::Put(key.as_ref().to_vec(), value.as_ref().to_vec()));
    }

    pub fn delete(&mut self, key: impl AsRef<[u8]>) {
        self.ops.push(WriteOp::Delete(key.as_ref().to_vec()));
    }

    pub fn len(&self) -> usize {
        self.ops.len()
    }

    pub fn is_empty(&self) -> bool {
        self.ops.is_empty()
    }
}
