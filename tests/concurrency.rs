use std::collections::BTreeSet;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::mpsc;
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;
use version_store::{Config, Store};

#[test]
fn concurrent_deletes_and_compaction_do_not_change_a_long_snapshot() {
    let store = Store::new(Config {
        flush_entries: 1_000_000,
        compaction_trigger_segments: 4,
        snapshot_ttl: Duration::from_secs(600),
        background_compaction: false,
    });
    let rows = 30_000usize;
    for id in 0..rows {
        store.put(format!("k-{id:05}"), b"stable");
    }
    store.flush();

    let snapshot = store.snapshot();
    let stop = Arc::new(AtomicBool::new(false));
    let mutations = Arc::new(AtomicUsize::new(0));
    let deleted_keys = Arc::new(Mutex::new(BTreeSet::<Vec<u8>>::new()));
    let new_keys = Arc::new(Mutex::new(BTreeSet::<Vec<u8>>::new()));
    let (started_tx, started_rx) = mpsc::channel();
    let writer = {
        let store = Arc::clone(&store);
        let stop = Arc::clone(&stop);
        let mutations = Arc::clone(&mutations);
        let deleted_keys = Arc::clone(&deleted_keys);
        let new_keys = Arc::clone(&new_keys);
        thread::spawn(move || {
            let mut id = 0usize;
            let mut announced = false;
            while !stop.load(Ordering::Relaxed) {
                let old_key = format!("k-{id:05}");
                let new_key = format!("new-{id:05}");
                store.delete(&old_key);
                store.put(&new_key, b"side");
                store.flush();
                if id.is_multiple_of(3) {
                    store.compact_now();
                }
                deleted_keys.lock().unwrap().insert(old_key.into_bytes());
                new_keys.lock().unwrap().insert(new_key.into_bytes());
                id = (id + 1) % rows;
                mutations.fetch_add(1, Ordering::Relaxed);
                if !announced {
                    started_tx.send(()).unwrap();
                    announced = true;
                }
            }
        })
    };
    started_rx.recv().expect("writer made progress");

    let mut iter = snapshot.iter();
    let mut seen = 0usize;
    let mut previous: Option<Arc<[u8]>> = None;
    for _ in 0..rows {
        let (key, value) = iter.next().expect("snapshot row");
        if let Some(previous) = &previous {
            assert!(previous < &key);
        }
        assert_eq!(&value[..], b"stable");
        previous = Some(key);
        seen += 1;
    }
    assert!(iter.next().is_none());
    assert_eq!(seen, rows);

    stop.store(true, Ordering::Relaxed);
    writer.join().expect("writer thread");
    assert!(mutations.load(Ordering::Relaxed) > 0);
    assert!(store.stats().compactions > 0);

    let latest: Vec<_> = store.snapshot().iter().collect();
    let actual: BTreeSet<Vec<u8>> = latest.iter().map(|(key, _)| key.to_vec()).collect();
    assert_eq!(actual.len(), latest.len(), "iterator emitted a duplicate");
    let mut expected: BTreeSet<Vec<u8>> = (0..rows)
        .map(|id| format!("k-{id:05}").into_bytes())
        .collect();
    for key in deleted_keys.lock().unwrap().iter() {
        expected.remove(key);
    }
    expected.extend(new_keys.lock().unwrap().iter().cloned());
    assert_eq!(actual, expected);
    for (key, value) in latest {
        if key.starts_with(b"new-") {
            assert_eq!(&value[..], b"side");
        }
    }
}
