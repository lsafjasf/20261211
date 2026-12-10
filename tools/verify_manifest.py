#!/usr/bin/env python3
"""Backup dual-target recovery-point manifest gate.

Subcommands:
  verify-manifest  Reconcile RP manifests exported from target A and B.
  check-policy     Diff retention / verification policy against a baseline.

Exit code 0 means the gate passes; any non-zero result blocks cutover.
"""

import argparse
import json
import sys


def load_jsonl(path):
    rows = {}
    with open(path, encoding="utf-8") as handle:
        for line_no, line in enumerate(handle, 1):
            line = line.strip()
            if not line:
                continue
            try:
                row = json.loads(line)
            except json.JSONDecodeError as exc:
                raise SystemExit(f"{path}:{line_no}: invalid JSON: {exc}") from exc
            rp_id = row.get("rp_id")
            if not rp_id:
                raise SystemExit(f"{path}:{line_no}: missing rp_id")
            if rp_id in rows:
                raise SystemExit(f"{path}:{line_no}: duplicate rp_id {rp_id}")
            rows[rp_id] = row
    return rows


COMPARE_FIELDS = ("size_bytes", "checksum_algo", "checksum", "expire_at")


def verify_manifest(args):
    target_a = load_jsonl(args.a)
    target_b = load_jsonl(args.b)
    all_ids = sorted(set(target_a) | set(target_b))
    problems = []
    dual_verified = 0

    for rp_id in all_ids:
        row_a = target_a.get(rp_id)
        row_b = target_b.get(rp_id)
        if row_a is None or row_b is None:
            side = "B" if row_a else "A"
            problems.append((rp_id, "MISSING", f"absent on target {side}"))
            continue
        mismatches = [
            field
            for field in COMPARE_FIELDS
            if row_a.get(field) != row_b.get(field)
        ]
        if mismatches:
            problems.append(
                (rp_id, "CORRUPT", f"field mismatch: {', '.join(mismatches)}")
            )
            continue
        if row_a.get("verify") != "PASS" or row_b.get("verify") != "PASS":
            problems.append(
                (rp_id, "UNVERIFIED", "verify is not PASS on both targets")
            )
            continue
        dual_verified += 1

    print("== dual-target manifest reconciliation ==")
    print(f"target A RPs : {len(target_a)}")
    print(f"target B RPs : {len(target_b)}")
    print(f"logical RPs  : {len(all_ids)}")
    print(f"dual verified: {dual_verified}")
    coverage = (dual_verified / len(all_ids) * 100.0) if all_ids else 0.0
    print(f"coverage     : {coverage:.2f}%")

    if problems:
        print(f"\nBLOCKED: {len(problems)} problem(s)")
        for rp_id, status, detail in problems:
            print(f"  [{status}] {rp_id}: {detail}")
        return 1

    if len(target_a) != len(target_b) or len(target_a) != len(all_ids):
        print("\nBLOCKED: RP count conservation check failed")
        return 1

    print("\nPASS: every recovery point is dual-present and dual-verified")
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)

    p_verify = sub.add_parser("verify-manifest", help="reconcile two RP manifests")
    p_verify.add_argument("--a", required=True, help="manifest from target A")
    p_verify.add_argument("--b", required=True, help="manifest from target B")
    p_verify.set_defaults(func=verify_manifest)

    p_policy = sub.add_parser(
        "check-policy", help="fail on any retention/verification downgrade"
    )
    p_policy.add_argument("--baseline", required=True, help="locked baseline policy")
    p_policy.add_argument("--candidate", required=True, help="policy to validate")
    p_policy.set_defaults(func=check_policy)

    args = parser.parse_args()
    sys.exit(args.func(args))


def load_json(path):
    with open(path, encoding="utf-8") as handle:
        return json.load(handle)


def check_policy(args):
    baseline = load_json(args.baseline)
    candidate = load_json(args.candidate)
    violations = []

    def walk(base, cand, prefix):
        if isinstance(base, dict):
            for key, base_value in base.items():
                name = f"{prefix}.{key}" if prefix else key
                if key not in cand:
                    violations.append(f"{name}: missing in candidate")
                    continue
                walk(base_value, cand[key], name)
        elif isinstance(base, bool) or isinstance(base, str):
            if base != cand:
                violations.append(f"{prefix}: {cand!r} is weaker than {base!r}")
        elif isinstance(base, (int, float)):
            if cand < base:
                violations.append(
                    f"{prefix}: {cand} is below baseline {base}"
                )
        else:
            if base != cand:
                violations.append(f"{prefix}: {cand!r} differs from {base!r}")

    walk(baseline, candidate, "")

    print("== retention / verification policy check ==")
    if violations:
        print(f"BLOCKED: {len(violations)} downgrade(s) detected")
        for item in violations:
            print(f"  [DOWNGRADE] {item}")
        return 1

    print("PASS: candidate policy preserves every baseline guarantee")
    return 0


if __name__ == "__main__":
    main()
