use std::collections::BTreeMap;
use std::time::Duration;
use version_store::{Config, Store};

struct Rng(u64);

impl Rng {
    fn next(&mut self) -> u64 {
        self.0 = self.0.wrapping_mul(6364136223846793005).wrapping_add(1);
        self.0
    }
}

fn key(id: u64) -> String {
    format!("key-{id:05}")
}

fn assert_snapshot(store: &Store, model: &BTreeMap<Vec<u8>, Vec<u8>>) {
    let rows: Vec<_> = store.snapshot().iter().collect();
    assert_eq!(rows.len(), model.len());
    let mut expected = model.iter();
    for (key, value) in rows {
        let (model_key, model_value) = expected.next().expect("missing model row");
        assert_eq!(&key[..], &model_key[..]);
        assert_eq!(&value[..], &model_value[..]);
    }
    assert!(expected.next().is_none());
}

#[test]
fn random_writes_flushes_and_compactions_match_the_model() {
    let store = Store::new(Config {
        flush_entries: 37,
        compaction_trigger_segments: 3,
        snapshot_ttl: Duration::from_secs(600),
        background_compaction: false,
    });
    let mut rng = Rng(0x5eed_cafe);
    let mut model = BTreeMap::<Vec<u8>, Vec<u8>>::new();

    for step in 0..30_000u64 {
        let id = rng.next() % 2_000;
        let key_string = key(id);
        match rng.next() % 100 {
            0..=59 => {
                let value = format!("value-{step}").into_bytes();
                store.put(&key_string, &value);
                model.insert(key_string.into_bytes(), value);
            }
            60..=79 => {
                store.delete(&key_string);
                model.remove(key_string.as_bytes());
            }
            80..=89 => store.flush(),
            _ => {
                store.compact_now();
            }
        }
        if step % 257 == 0 {
            assert_snapshot(&store, &model);
        }
    }

    store.flush();
    store.compact_now();
    assert_snapshot(&store, &model);
}
