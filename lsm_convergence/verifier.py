"""Independent verification of convergence actions against committed versions."""

from __future__ import annotations

from dataclasses import asdict, dataclass, field

from .commitlog import CommitLog
from .model import ConvergencePlan


@dataclass(slots=True)
class PlanVerification:
    plan_id: str
    action_count: int
    consistent_count: int
    consistency_rate: float
    passed: bool
    mismatches: list[dict[str, object]] = field(default_factory=list)
    missing_keys: list[str] = field(default_factory=list)
    extra_keys: list[str] = field(default_factory=list)

    def to_dict(self) -> dict[str, object]:
        return asdict(self)


class PlanVerifier:
    def __init__(self, commit_log: CommitLog) -> None:
        self.commit_log = commit_log

    def verify(
        self,
        plan: ConvergencePlan,
        expected_keys: list[str] | tuple[str, ...] | set[str] | None = None,
    ) -> PlanVerification:
        mismatches: list[dict[str, object]] = []
        seen_keys: set[str] = set()
        consistent_count = 0

        for action in plan.actions:
            seen_keys.add(action.key)
            latest = self.commit_log.latest(action.key)
            target = action.target
            ok = (
                latest is not None
                and latest.key == target.key == action.key
                and latest.sequence == target.sequence
                and latest.value == target.value
                and latest.digest == target.digest
                and latest.matches(target)
            )
            if ok:
                consistent_count += 1
            else:
                mismatches.append(
                    {
                        "key": action.key,
                        "kind": action.kind.value,
                        "action_sequence": target.sequence,
                        "committed_sequence": latest.sequence if latest else None,
                        "action_digest": target.digest,
                        "committed_digest": latest.digest if latest else None,
                    }
                )

        if expected_keys is None:
            expected: set[str] = set(seen_keys)
        else:
            expected = set(expected_keys)

        missing_keys = sorted(expected - seen_keys)
        extra_keys = sorted(seen_keys - expected)
        action_count = plan.action_count
        consistency_rate = consistent_count / action_count if action_count else 1.0
        passed = (
            consistency_rate == 1.0
            and not mismatches
            and not missing_keys
            and not extra_keys
        )

        return PlanVerification(
            plan_id=plan.plan_id,
            action_count=action_count,
            consistent_count=consistent_count,
            consistency_rate=consistency_rate,
            passed=passed,
            mismatches=mismatches,
            missing_keys=missing_keys,
            extra_keys=extra_keys,
        )
