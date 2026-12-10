"""Deterministic local convergence plan generation."""

from __future__ import annotations

import time

from .commitlog import CommitLog
from .detector import ConflictDetector
from .model import (
    ActionType,
    ConvergenceAction,
    ConvergencePlan,
    DEFAULT_PLAN_ID,
    PLAN_DELAY_SECONDS,
)
from .storage import LSMTree


class LocalConvergencePlanner:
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
        self.detector = ConflictDetector(commit_log)

    def build_plan(
        self,
        keys: list[str] | tuple[str, ...] | None = None,
        now: float | None = None,
    ) -> ConvergencePlan:
        selected_keys = sorted(self.tree.all_keys() if keys is None else keys)
        created_at = time.time() if now is None else now
        actions: list[ConvergenceAction] = []

        for key in selected_keys:
            candidates = self.tree.candidates(key)
            evidence = self.detector.detect(key, candidates)
            if evidence is None:
                continue

            target = self.commit_log.latest(key)
            if target is None:
                continue

            action_type = (
                ActionType.CONVERGE_TOMBSTONE
                if target.is_tombstone
                else ActionType.CONVERGE_VALUE
            )
            actions.append(
                ConvergenceAction(
                    key=key,
                    kind=evidence.kind,
                    action_type=action_type,
                    target=target,
                    superseded_record_ids=evidence.candidate_ids,
                    convergence_layer=0,
                )
            )

        return ConvergencePlan(
            plan_id=self.plan_id,
            created_at=created_at,
            delay_seconds=self.delay_seconds,
            actions=actions,
        )
