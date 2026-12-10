import json
import unittest

from contract_negotiation.coexistence import CoexistenceWindow
from contract_negotiation.protocol import (
    V1,
    V2,
    FrameError,
    MissingFieldError,
    NegotiationError,
    TypeDowngradeError,
    UnknownContractVersion,
    decode_message,
    frame_from_record,
    negotiate_versions,
)
from contract_negotiation.workload import build_event_record


def v2_frame_bytes() -> bytes:
    record = build_event_record("unit", 3, V2)
    return frame_from_record("unit-session", 3, record).encode()


def mutate_frame(**record_overrides) -> bytes:
    envelope = json.loads(v2_frame_bytes().decode("utf-8"))
    envelope["record"].update(record_overrides)
    return json.dumps(envelope, separators=(",", ":")).encode("utf-8")


class NegotiationTests(unittest.TestCase):
    def test_highest_common_version_is_selected(self) -> None:
        self.assertEqual(negotiate_versions((V2, V1), (V2, V1)), V2)
        self.assertEqual(negotiate_versions((V2, V1), (V1,)), V1)
        self.assertEqual(negotiate_versions((V1,), (V2, V1)), V1)

    def test_no_common_version_fails_without_silent_fallback(self) -> None:
        with self.assertRaises(NegotiationError):
            negotiate_versions((V2,), (V1,))


class CodecContractTests(unittest.TestCase):
    def test_v2_roundtrip_is_byte_stable_and_preserves_extensions(self) -> None:
        raw = v2_frame_bytes()
        message = decode_message(
            raw, expected_version=V2, expected_session_id="unit-session"
        )
        self.assertEqual(message.record.contract_version, V2)
        self.assertEqual(message.record.region, "cn-east-1")
        self.assertEqual(message.record.extensions["x-trace-id"], "trace-unit-000003")

        reparsed = frame_from_record(
            message.frame.session_id, message.frame.sequence, message.record
        ).encode()
        self.assertEqual(reparsed, raw)

    def test_v1_decoder_treats_v2_field_as_unknown_extension(self) -> None:
        envelope = json.loads(v2_frame_bytes().decode("utf-8"))
        envelope["contract_version"] = V1
        envelope["record"]["region"] = "cn-east-1"
        raw = json.dumps(envelope, separators=(",", ":")).encode("utf-8")

        message = decode_message(raw, expected_version=V1, expected_session_id="unit-session")
        self.assertEqual(message.record.contract_version, V1)
        self.assertIsNone(message.record.region)
        self.assertEqual(message.record.extensions["region"], "cn-east-1")

    def test_missing_required_field_is_rejected(self) -> None:
        envelope = json.loads(v2_frame_bytes().decode("utf-8"))
        del envelope["record"]["record_id"]
        raw = json.dumps(envelope, separators=(",", ":")).encode("utf-8")
        with self.assertRaises(MissingFieldError):
            decode_message(raw, expected_version=V2)

    def test_type_downgrades_are_rejected_without_coercion(self) -> None:
        bad_cases = [
            ("amount_minor", "12345"),
            ("amount_minor", 12345.0),
            ("amount_minor", True),
            ("sequence", "3"),
            ("sequence", 3.0),
            ("currency", 156),
            ("tags", ["dual-stack", 1]),
        ]
        for field, value in bad_cases:
            with self.subTest(field=field, value=value):
                raw = mutate_frame(**{field: value})
                with self.assertRaises(TypeDowngradeError):
                    decode_message(raw, expected_version=V2)

    def test_session_and_version_pinning_is_enforced(self) -> None:
        raw = v2_frame_bytes()
        with self.assertRaises(FrameError):
            decode_message(raw, expected_version=V1)
        with self.assertRaises(FrameError):
            decode_message(raw, expected_session_id="other")

    def test_unknown_contract_version_is_rejected(self) -> None:
        envelope = json.loads(v2_frame_bytes().decode("utf-8"))
        envelope["contract_version"] = 99
        raw = json.dumps(envelope, separators=(",", ":")).encode("utf-8")
        with self.assertRaises(UnknownContractVersion):
            decode_message(raw)


class CoexistenceTests(unittest.TestCase):
    def test_old_version_available_for_exact_ten_minutes(self) -> None:
        window = CoexistenceWindow(cutover_at=100.0)
        self.assertEqual(window.window_seconds, 600.0)
        self.assertTrue(window.is_available(V1, 100.0))
        self.assertTrue(window.is_available(V1, 699.999))
        self.assertTrue(window.is_available(V1, 700.0))
        self.assertFalse(window.is_available(V1, 700.001))
        self.assertTrue(window.boundary_audit()["passed"])


if __name__ == "__main__":
    unittest.main()
