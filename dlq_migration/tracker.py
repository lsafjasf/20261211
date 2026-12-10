"""增量追踪：迁移期间的新增/变更/删除立即落 outbox，并由 delta 循环追平到目标端。"""

from __future__ import annotations

import time
from typing import Callable, Optional

from .store import DeadLetterStore


class DeltaSync:
    """从源端 outbox 重放变更到目标端，幂等、可断点续放。"""

    CHECKPOINT_KEY = "delta.last_seq"

    def __init__(self, source: DeadLetterStore, target: DeadLetterStore,
                 batch_size: int = 2000):
        self.source = source
        self.target = target
        self.batch_size = batch_size

    def _last_applied(self) -> int:
        raw = self.target.load_checkpoint(self.CHECKPOINT_KEY)
        return int(raw) if raw is not None else 0

    def sync_once(self, upto_seq: Optional[int] = None) -> int:
        """重放一轮，返回本次应用的变更条数。"""
        applied = 0
        last = self._last_applied()
        ceiling = upto_seq if upto_seq is not None else self.source.max_outbox_seq()
        while last < ceiling:
            events = self.source.drain_outbox(last, self.batch_size)
            events = [e for e in events if e[0] <= ceiling]
            if not events:
                break
            upsert_ids = [e[1] for e in events if e[2] == "upsert"]
            delete_ids = [e[1] for e in events if e[2] == "delete"]
            if upsert_ids:
                # 重放时取源端当前状态：同一记录多次变更天然收敛到最新值
                self.target.upsert_many(self.source.get_many(upsert_ids), track=False)
            if delete_ids:
                self.target.delete_many(delete_ids, track=False)
            last = events[-1][0]
            applied += len(events)
            self.target.save_checkpoint(self.CHECKPOINT_KEY, str(last))
        return applied

    def sync_until_caught_up(self, max_lag: int = 100, idle_rounds: int = 2,
                             poll_interval: float = 0.2,
                             on_progress: Optional[Callable[[int], None]] = None) -> None:
        """循环追平：连续 idle_rounds 轮滞后量 <= max_lag 视为追平。"""
        idle = 0
        while idle < idle_rounds:
            self.sync_once()
            lag = self.source.max_outbox_seq() - self._last_applied()
            idle = idle + 1 if lag <= max_lag else 0
            if on_progress:
                on_progress(lag)
            if lag > max_lag:
                time.sleep(poll_interval)
