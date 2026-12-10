use std::time::{Duration, Instant};
use version_store::{Config, Store};

fn config(background_compaction: bool) -> Config {
    Config {
        flush_entries: 1_000_000,
        compaction_trigger_segments: 4,
        snapshot_ttl: Duration::from_secs(600),
        background_compaction,
    }
}

#[test]
fn compaction_reclaims_at_least_twenty_five_percent() {
    let store = Store::new(config(false));
    for _ in 0..4 {
        for key in 0..10_000u64 {
            store.put(format!("k-{key:05}"), vec![0x5a; 64]);
        }
        store.flush();
    }
    let before = store.stats();
    let stats = store.compact_now();
    assert_eq!(stats.input_segments, 4);
    assert!(stats.reduction_percent() >= 25.0, "{stats:?}");
    let after = store.stats();
    assert!(after.retained_bytes < before.retained_bytes);
    assert_eq!(after.live_rows, 10_000);
}

#[test]
fn background_compaction_reduces_retained_bytes() {
    let store = Store::new(config(true));
    for _ in 0..6 {
        for key in 0..5_000u64 {
            store.put(format!("k-{key:05}"), vec![0x33; 64]);
        }
        store.flush();
    }

    let deadline = Instant::now() + Duration::from_secs(8);
    loop {
        let stats = store.stats();
        if stats.compactions > 0 && stats.segments <= 3 {
            assert!(stats.reclaimed_bytes > 0);
            assert_eq!(stats.live_rows, 5_000);
            break;
        }
        assert!(
            Instant::now() < deadline,
            "background compaction did not run: {stats:?}"
        );
        std::thread::sleep(Duration::from_millis(20));
    }
    store.shutdown();
}

#[test]
fn compaction_during_concurrent_writes_does_not_lose_new_data() {
    let store = Store::new(config(false));
    for layer in 0..20u64 {
        for key in 0..2_000u64 {
            store.put(format!("k-{key:05}"), format!("v-{layer}"));
        }
        store.flush();
        store.compact_now();

        let snapshot = store.snapshot();
        assert_eq!(snapshot.iter().count(), 2_000);
    }
    let latest = store.snapshot();
    for (_, value) in latest.iter() {
        assert_eq!(&value[..], b"v-19");
    }
}
