from __future__ import annotations

from dataclasses import dataclass, field
from typing import Callable


class DownstreamTransientError(RuntimeError):
    pass


@dataclass(frozen=True)
class EffectEvent:
    token: str
    event_id: int
    result_body: bytes


@dataclass
class IdempotentEffectLog:
    """Models a downstream system that honors a stable idempotency token.

    `apply` is called by the request worker. Repeated calls with the same token
    are deduplicated by the downstream system and do not create another
    physical side effect.
    """

    applied: dict[str, EffectEvent] = field(default_factory=dict)
    call_count: int = 0
    downstream_dedup_hits: int = 0
    business_invocations: int = 0
    failed_tokens: set[str] = field(default_factory=set)

    def apply(
        self,
        token: str,
        operation: Callable[[], bytes],
        *,
        fail_once_for_token: str | None = None,
    ) -> EffectEvent:
        self.call_count += 1
        if token in self.applied:
            self.downstream_dedup_hits += 1
            return self.applied[token]
        if fail_once_for_token == token and token not in self.failed_tokens:
            self.failed_tokens.add(token)
            raise DownstreamTransientError("simulated transient downstream failure")
        self.business_invocations += 1
        body = operation()
        event = EffectEvent(
            token=token,
            event_id=len(self.applied) + 1,
            result_body=body,
        )
        self.applied[token] = event
        return event

    @property
    def physical_effect_count(self) -> int:
        return len(self.applied)

    @property
    def duplicate_physical_effects(self) -> int:
        tokens = [event.token for event in self.applied.values()]
        return len(tokens) - len(set(tokens))
