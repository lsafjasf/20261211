"""Point-query facade that combines fast LSM reads with local plan repair."""

from __future__ import annotations

from dataclasses import dataclass

from .commitlog import CommitLog
from .model import DEFAULT_PLAN_ID, LookupResult, PLAN_DELAY_SECONDS
from .planner import LocalConvergencePlanner
from .storage import LSMTree
from .verifier import PlanVerification, PlanVerifier


@dataclass(slots=True)
class EngineMetrics:
    lookups: int = 0
    healthy_lookups: int = 0
    conflict_lookups: int = 0
    missing_lookups: int = 0
    plans_generated: int = 0
    registered_actions: int = 0
    applied_keys: int = 0
    healthy_plan_rejections: int = 0


class LocalConvergenceEngine:
    def __init__(
        self,
        tree: LSMTree,
        commit_log: CommitLog,
        plan_id: str = DEFAULT_PLAN_ID,
        delay_seconds: float = PLAN_DELAY_SECONDS,
    ) -> None:
        self.tree = tree
        self.commit_log = commit_log
        self.plan_id = plan_id
        self.delay_seconds = delay_seconds
        self.planner = LocalConvergencePlanner(tree, commit_log, plan_id, delay_seconds)
        self.verifier = PlanVerifier(commit_log)
        self.metrics = EngineMetrics()
        self.lazy_actions: dict[str, object] = {}

    def lookup(self, key: str) -> LookupResult:
        self.metrics.lookups += 1
        candidates = self.tree.candidates(key)
        expected = self.commit_log.latest(key)

        if expected is None and not candidates:
            self.metrics.missing_lookups += 1
            return LookupResult(key=key, found=False, value=None, sequence=None, conflict=False)

        evidence = self.planner.detector.detect(key, candidates)
        if evidence is None:
            active = [record for record in candidates if not record.retired]
            record = active[0] if active else None
            if record is None:
                return LookupResult(
                    key=key,
                    found=expected is not None and not expected.is_tombstone,
                    value=expected.value if expected else None,
                    sequence=expected.sequence if expected else None,
                    conflict=False,
                    plan_id=self.plan_id,
                )
            return LookupResult(
                key=key,
                found=not record.is_tombstone,
                value=record.value,
                sequence=record.sequence,
                conflict=False,
                plan_id=self.plan_id,
            )

        lazy_plan = self.planner.build_plan(keys=[key])
        action = lazy_plan.actions[0]
        self.lazy_actions[key] = action
        self.metrics.plans_generated += 1
        self.metrics.registered_actions += 1

        return LookupResult(
            key=key,
            found=not expected.is_tombstone,
            value=expected.value,
            sequence=expected.sequence,
            conflict=True,
            plan_id=self.plan_id,
            conflict_kind=evidence.kind.value,
        )

    def generate_plan(self, keys=None, now=None):
        return self.planner.build_plan(keys=keys, now=now)

    def verify_plan(self, plan, expected_keys=None) -> PlanVerification:
        return self.verifier.verify(plan, expected_keys=expected_keys)
