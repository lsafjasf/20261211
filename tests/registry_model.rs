use std::collections::{BTreeMap, BTreeSet};

use vex_frame::{ExtensionKey, ExtensionRegistry, Registration, RegistrationConflict};

#[test]
fn registration_outcomes_match_state_model_exactly() {
    let mut registry = ExtensionRegistry::new();
    let mut active = BTreeMap::<u16, u16>::new();
    let mut known = BTreeSet::<ExtensionKey>::new();
    let mut random = 0x243f_6a88_85a3_08d3_u64;

    for _ in 0..100_000 {
        let id = 1 + (next(&mut random) % 19) as u16;
        let version = 1 + (next(&mut random) % 9) as u16;
        let key = ExtensionKey::new(id, version);
        let active_before = active.get(&id).copied();
        let expected = match active_before {
            None => Ok(Registration {
                key,
                previous_version: None,
            }),
            Some(current) if version > current => Ok(Registration {
                key,
                previous_version: Some(current),
            }),
            Some(current) if version == current => {
                Err(RegistrationConflict::DuplicateRegistration {
                    key,
                    active_version: current,
                })
            }
            Some(current) => Err(RegistrationConflict::VersionRollback {
                key,
                active_version: current,
            }),
        };

        assert_eq!(registry.register(id, version), expected);
        if expected.is_ok() {
            active.insert(id, version);
            known.insert(key);
        } else {
            assert_eq!(active.get(&id).copied(), active_before);
        }

        for current_id in 1..=19 {
            assert_eq!(
                registry.active_version(current_id),
                active.get(&current_id).copied()
            );
            assert_eq!(
                registry.known_versions(current_id).collect::<Vec<_>>(),
                known
                    .iter()
                    .filter(|entry| entry.id == current_id)
                    .map(|entry| entry.version)
                    .collect::<Vec<_>>()
            );
        }
    }

    assert_eq!(registry.active_len(), active.len());
    assert_eq!(registry.known_len(), known.len());
}

fn next(state: &mut u64) -> u64 {
    *state = state
        .wrapping_mul(2_862_933_555_777_941_757)
        .wrapping_add(3_037_000_493);
    *state
}
