use std::io::Cursor;

use vex_frame::{
    decode_record, encode_record, encode_record_v1, ExtensionInput, ExtensionKey,
    ExtensionRegistry, ExtensionState, RecordReader, RegistrationConflict, StreamError,
};

fn registry() -> ExtensionRegistry {
    let mut registry = ExtensionRegistry::new();
    registry.register(1, 1).unwrap();
    registry.register(3, 1).unwrap();
    registry
}

#[test]
fn unknown_extension_skips_only_itself() {
    let bytes = encode_record_v1(
        b"core",
        &[
            ExtensionInput::new(1, 1, b"known-a"),
            ExtensionInput::new(2, 7, b"unknown-payload"),
            ExtensionInput::new(3, 1, b"known-b"),
        ],
    )
    .unwrap();

    let (record, consumed) = decode_record(&bytes, &registry()).unwrap();
    assert_eq!(consumed, bytes.len());
    assert_eq!(record.core, b"core");
    assert_eq!(record.extensions.len(), 3);
    assert_eq!(record.extensions[0].key, ExtensionKey::new(1, 1));
    assert_eq!(record.extensions[0].payload, b"known-a");
    assert_eq!(record.extensions[0].state, ExtensionState::Known);
    assert_eq!(record.extensions[1].key, ExtensionKey::new(2, 7));
    assert_eq!(record.extensions[1].payload, b"unknown-payload");
    assert_eq!(record.extensions[1].state, ExtensionState::Unknown);
    assert_eq!(record.extensions[2].key, ExtensionKey::new(3, 1));
    assert_eq!(record.extensions[2].payload, b"known-b");
    assert_eq!(record.extensions[2].state, ExtensionState::Known);
}

#[test]
fn unknown_extension_does_not_hide_extensions_in_adjacent_records() {
    let first = encode_record_v1(
        b"first",
        &[
            ExtensionInput::new(2, 1, b"skip-me"),
            ExtensionInput::new(1, 1, b"still-here"),
        ],
    )
    .unwrap();
    let second = encode_record_v1(
        b"second",
        &[
            ExtensionInput::new(9, 9, b"also-unknown"),
            ExtensionInput::new(3, 1, b"tail"),
        ],
    )
    .unwrap();
    let mut stream = first.clone();
    stream.extend_from_slice(&second);

    let mut reader = RecordReader::new(Cursor::new(stream));
    let registry = registry();
    let one = reader.next_record(&registry).unwrap().unwrap();
    assert_eq!(one.core, b"first");
    assert_eq!(one.extensions[1].payload, b"still-here");
    let two = reader.next_record(&registry).unwrap().unwrap();
    assert_eq!(two.core, b"second");
    assert_eq!(two.extensions[0].payload, b"also-unknown");
    assert_eq!(two.extensions[1].payload, b"tail");
    assert!(reader.next_record(&registry).unwrap().is_none());
}

#[test]
fn duplicate_and_rollback_are_stably_classified() {
    let mut registry = ExtensionRegistry::new();
    assert_eq!(registry.register(7, 1).unwrap().previous_version, None);
    assert_eq!(registry.register(7, 3).unwrap().previous_version, Some(1));

    let duplicate = registry.register(7, 3).unwrap_err();
    assert_eq!(
        duplicate,
        RegistrationConflict::DuplicateRegistration {
            key: ExtensionKey::new(7, 3),
            active_version: 3,
        }
    );
    let rollback = registry.register(7, 2).unwrap_err();
    assert_eq!(
        rollback,
        RegistrationConflict::VersionRollback {
            key: ExtensionKey::new(7, 2),
            active_version: 3,
        }
    );

    for _ in 0..32 {
        assert_eq!(registry.register(7, 3), Err(duplicate));
        assert_eq!(registry.register(7, 2), Err(rollback));
    }
    assert_eq!(registry.active_version(7), Some(3));
    assert_eq!(registry.known_len(), 2);
}

#[test]
fn accepted_history_remains_decodable_after_upgrade() {
    let mut registry = ExtensionRegistry::new();
    registry.register(4, 1).unwrap();
    registry.register(4, 2).unwrap();
    assert!(registry.is_known(4, 1));
    assert!(registry.is_known(4, 2));
    assert_eq!(registry.active_version(4), Some(2));

    let bytes = encode_record_v1(
        b"",
        &[
            ExtensionInput::new(4, 1, b"old"),
            ExtensionInput::new(4, 2, b"new"),
        ],
    )
    .unwrap();
    let (record, _) = decode_record(&bytes, &registry).unwrap();
    assert_eq!(record.known_count(), 2);
    assert_eq!(record.extensions[0].payload, b"old");
    assert_eq!(record.extensions[1].payload, b"new");
}

#[test]
fn malformed_record_does_not_consume_adjacent_record() {
    let mut malformed = encode_record_v1(b"bad", &[ExtensionInput::new(1, 1, b"payload")]).unwrap();
    let extension_length_offset = 12 + 4 + 3 + 4 + 6;
    malformed[extension_length_offset..extension_length_offset + 4]
        .copy_from_slice(&u32::MAX.to_le_bytes());

    let good = encode_record_v1(b"good", &[ExtensionInput::new(3, 1, b"ok")]).unwrap();
    malformed.extend_from_slice(&good);

    let mut reader = RecordReader::new(Cursor::new(malformed));
    let error = reader.next_record(&registry()).unwrap_err();
    assert_eq!(error.record_index(), Some(0));
    let record = reader.next_record(&registry()).unwrap().unwrap();
    assert_eq!(record.core, b"good");
    assert_eq!(record.extensions[0].payload, b"ok");
}

#[test]
fn oversized_frame_is_skipped_before_next_record() {
    let oversized = encode_record_v1(&[0_u8; 128], &[]).unwrap();
    let good = encode_record_v1(b"next", &[ExtensionInput::new(1, 1, b"x")]).unwrap();
    let mut stream = oversized;
    stream.extend_from_slice(&good);

    let mut reader = RecordReader::with_limit(Cursor::new(stream), 32);
    match reader.next_record(&registry()).unwrap_err() {
        StreamError::FrameTooLarge {
            record_index,
            declared,
            limit,
        } => {
            assert_eq!(record_index, 0);
            assert_eq!(declared, 136);
            assert_eq!(limit, 32);
        }
        other => panic!("unexpected error: {other}"),
    }
    assert_eq!(
        reader.next_record(&registry()).unwrap().unwrap().core,
        b"next"
    );
}

#[test]
fn decode_reports_consumed_bytes_for_back_to_back_records() {
    let first = encode_record_v1(b"a", &[]).unwrap();
    let second = encode_record_v1(b"b", &[]).unwrap();
    let mut stream = first.clone();
    stream.extend_from_slice(&second);

    let (record, consumed) = decode_record(&stream, &ExtensionRegistry::new()).unwrap();
    assert_eq!(record.core, b"a");
    assert_eq!(consumed, first.len());
    let (record, consumed) = decode_record(&stream[consumed..], &ExtensionRegistry::new()).unwrap();
    assert_eq!(record.core, b"b");
    assert_eq!(consumed, second.len());
}

#[test]
fn unsupported_version_is_classified() {
    let bytes = encode_record(2, 0, b"", &[]).unwrap();
    assert_eq!(
        decode_record(&bytes, &ExtensionRegistry::new()).unwrap_err(),
        vex_frame::DecodeError::UnsupportedFormatVersion(2)
    );
}

#[test]
fn unsupported_version_frame_is_skipped_before_next_record() {
    let unsupported = encode_record(2, 0, b"future", &[]).unwrap();
    let good = encode_record_v1(b"next", &[]).unwrap();
    let mut stream = unsupported;
    stream.extend_from_slice(&good);

    let mut reader = RecordReader::new(Cursor::new(stream));
    match reader.next_record(&registry()).unwrap_err() {
        StreamError::Decode {
            record_index,
            source: vex_frame::DecodeError::UnsupportedFormatVersion(2),
        } => assert_eq!(record_index, 0),
        other => panic!("unexpected error: {other}"),
    }
    assert_eq!(
        reader.next_record(&registry()).unwrap().unwrap().core,
        b"next"
    );
}

#[test]
fn extension_descriptor_stays_small_enough_for_memory_bound() {
    let descriptor = std::mem::size_of::<vex_frame::Extension<'_>>();
    assert!(
        descriptor <= 32,
        "extension descriptor is {descriptor} bytes"
    );
}

#[test]
fn versions_above_the_bitmap_are_still_indexed() {
    let mut registry = ExtensionRegistry::new();
    for version in [63, 64, 65, 1_000] {
        registry.register(8, version).unwrap();
    }
    assert_eq!(
        registry.known_versions(8).collect::<Vec<_>>(),
        vec![63, 64, 65, 1_000]
    );
    assert!(registry.is_known(8, 63));
    assert!(registry.is_known(8, 64));
    assert!(registry.is_known(8, 65));
    assert!(registry.is_known(8, 1_000));
    assert!(!registry.is_known(8, 66));

    let bytes = encode_record_v1(
        b"",
        &[
            ExtensionInput::new(8, 64, b"v64"),
            ExtensionInput::new(8, 65, b"v65"),
        ],
    )
    .unwrap();
    let (record, _) = decode_record(&bytes, &registry).unwrap();
    assert_eq!(record.known_count(), 2);
}

#[test]
fn oversized_declared_body_is_rejected_before_slicing() {
    let mut bytes = encode_record_v1(b"", &[]).unwrap();
    bytes[8..12].copy_from_slice(&u32::MAX.to_le_bytes());
    assert!(matches!(
        decode_record(&bytes, &ExtensionRegistry::new()),
        Err(vex_frame::DecodeError::RecordTooLarge { .. })
    ));
}

#[test]
fn impossible_extension_count_is_rejected_before_allocation() {
    let mut bytes = encode_record_v1(b"", &[]).unwrap();
    bytes[16..20].copy_from_slice(&u32::MAX.to_le_bytes());
    assert!(matches!(
        decode_record(&bytes, &ExtensionRegistry::new()),
        Err(vex_frame::DecodeError::ExtensionCountOutOfBounds { .. })
    ));
}

#[test]
fn every_legal_extension_chain_is_restored_exactly() {
    let mut registry = ExtensionRegistry::new();
    for id in (1_u16..=15).step_by(2) {
        for version in 1_u16..=4 {
            registry.register(id, version).unwrap();
        }
    }

    let mut random = 0x9e37_79b9_u64;
    let mut restored = 0_usize;
    let mut total_expected = 0_usize;
    for record_index in 0..2_000_u32 {
        let extension_count = (next(&mut random) % 9) as usize;
        let mut expected = Vec::with_capacity(extension_count);
        for extension_index in 0..extension_count {
            let id = 1 + (next(&mut random) % 16) as u16;
            let version = 1 + (next(&mut random) % 4) as u16;
            let flags = next(&mut random) as u16;
            let payload_len = (next(&mut random) % 33) as usize;
            let payload = (0..payload_len)
                .map(|offset| (record_index + extension_index as u32 + offset as u32) as u8)
                .collect::<Vec<_>>();
            expected.push((ExtensionKey::new(id, version), flags, payload));
        }
        let inputs = expected
            .iter()
            .map(|(key, flags, payload)| ExtensionInput {
                key: *key,
                flags: *flags,
                payload,
            })
            .collect::<Vec<_>>();
        let core = format!("record-{record_index}");
        let bytes = encode_record_v1(core.as_bytes(), &inputs).unwrap();
        let (record, consumed) = decode_record(&bytes, &registry).unwrap();

        assert_eq!(consumed, bytes.len());
        assert_eq!(record.core, core.as_bytes());
        assert_eq!(record.extensions.len(), expected.len());
        for (actual, (key, flags, payload)) in record.extensions.iter().zip(&expected) {
            assert_eq!(actual.key, *key);
            assert_eq!(actual.flags, *flags);
            assert_eq!(actual.payload, payload);
            let expected_state = if key.id % 2 == 1 {
                ExtensionState::Known
            } else {
                ExtensionState::Unknown
            };
            assert_eq!(actual.state, expected_state);
        }
        restored += expected.len();
        total_expected += expected.len();
    }
    assert!(total_expected > 5_000);
    assert_eq!(restored, total_expected);
}

#[test]
fn every_truncation_point_is_rejected_without_panicking() {
    let bytes = encode_record_v1(
        b"core",
        &[
            ExtensionInput::new(1, 1, b"one"),
            ExtensionInput::new(99, 1, b"unknown"),
        ],
    )
    .unwrap();
    for end in 0..bytes.len() {
        assert!(
            decode_record(&bytes[..end], &registry()).is_err(),
            "prefix of {end} bytes was accepted"
        );
    }
}

fn next(state: &mut u64) -> u64 {
    *state = state
        .wrapping_mul(6_364_136_223_846_793_005)
        .wrapping_add(1_442_695_040_888_963_407);
    *state
}
