use std::sync::Arc;
use std::thread;
use std::time::Duration;
use version_store::{Config, MAX_SNAPSHOT_TTL, Store};

fn test_config() -> Config {
    Config {
        flush_entries: 1_000_000,
        compaction_trigger_segments: 4,
        snapshot_ttl: MAX_SNAPSHOT_TTL,
        background_compaction: false,
    }
}

#[test]
fn snapshot_is_isolated_from_overwrites_and_deletes() {
    let store = Store::new(test_config());
    store.put("a", "a0");
    store.put("b", "b0");
    store.put("c", "c0");
    store.flush();

    let snapshot = store.snapshot();
    store.put("a", "a1");
    store.delete("b");
    store.put("d", "d1");
    store.flush();
    store.compact_now();

    let rows: Vec<_> = snapshot.iter().collect();
    assert_eq!(
        rows,
        vec![
            (Arc::from(&b"a"[..]), Arc::from(&b"a0"[..])),
            (Arc::from(&b"b"[..]), Arc::from(&b"b0"[..])),
            (Arc::from(&b"c"[..]), Arc::from(&b"c0"[..])),
        ]
    );

    let latest: Vec<_> = store.snapshot().iter().collect();
    assert_eq!(
        latest,
        vec![
            (Arc::from(&b"a"[..]), Arc::from(&b"a1"[..])),
            (Arc::from(&b"c"[..]), Arc::from(&b"c0"[..])),
            (Arc::from(&b"d"[..]), Arc::from(&b"d1"[..])),
        ]
    );
}

#[test]
fn iterator_deduplicates_every_level_and_hides_tombstones() {
    let store = Store::new(test_config());
    for layer in 0..8u64 {
        for key in 0..500u64 {
            store.put(
                format!("key-{key:04}").as_bytes(),
                format!("value-{layer}").as_bytes(),
            );
        }
        store.flush();
    }
    for key in (0..500u64).step_by(7) {
        store.delete(format!("key-{key:04}").as_bytes());
    }
    store.flush();

    let snapshot = store.snapshot();
    let rows: Vec<_> = snapshot.iter().collect();
    assert_eq!(rows.len(), 500 - 500usize.div_ceil(7));
    for pair in rows.windows(2) {
        assert!(pair[0].0 < pair[1].0);
    }
    for (key, value) in &rows {
        let number: usize = std::str::from_utf8(&key[5..]).unwrap().parse().unwrap();
        assert_ne!(number % 7, 0);
        assert_eq!(&value[..], b"value-7");
    }
}

#[test]
fn deletes_and_compaction_run_while_a_snapshot_is_consumed() {
    let store = Store::new(test_config());
    for key in 0..20_000u64 {
        store.put(format!("k-{key:05}").as_bytes(), b"old");
    }
    store.flush();

    let snapshot = store.snapshot();
    let mut iter = snapshot.iter();
    let mut seen = Vec::new();
    for index in 0..20_000u64 {
        let row = iter.next().expect("snapshot row");
        seen.push(row.0.clone());
        if index % 2_000 == 0 {
            store.delete(format!("k-{index:05}").as_bytes());
            store.flush();
            let _ = store.compact_now();
        }
    }
    assert!(iter.next().is_none());
    assert_eq!(seen.len(), 20_000);
    assert!(seen.windows(2).all(|pair| pair[0] < pair[1]));
}

#[test]
fn expired_snapshot_stops_returning_rows() {
    let store = Store::new(Config {
        snapshot_ttl: Duration::from_millis(10),
        ..test_config()
    });
    store.put("a", "value");
    store.flush();
    let snapshot = store.snapshot();
    thread::sleep(Duration::from_millis(20));
    assert!(snapshot.expired());
    assert_eq!(snapshot.iter().count(), 0);
}

#[test]
fn snapshot_ttl_is_capped_at_ten_minutes() {
    let store = Store::new(Config {
        snapshot_ttl: Duration::from_secs(3_600),
        ..test_config()
    });
    assert_eq!(store.config().snapshot_ttl, MAX_SNAPSHOT_TTL);
    let snapshot = store.snapshot();
    assert!(snapshot.remaining() <= MAX_SNAPSHOT_TTL);
    assert!(snapshot.remaining() > MAX_SNAPSHOT_TTL - Duration::from_secs(1));
}

#[test]
fn one_snapshot_supports_multiple_iterators_and_clones() {
    let store = Store::new(test_config());
    store.put("a", "1");
    store.put("b", "2");
    store.flush();

    let snapshot = store.snapshot();
    assert_eq!(snapshot.iter().count(), 2);
    assert_eq!(snapshot.iter().count(), 2);
    assert_eq!(snapshot.rows(), 2);

    let cloned = snapshot.clone();
    drop(snapshot);
    assert_eq!(store.stats().active_snapshots, 1);
    drop(cloned);
    assert_eq!(store.stats().active_snapshots, 0);
}
