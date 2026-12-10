"""快照迁移器：分块拷贝存量死信，检查点续传，结束后接 delta 追平。

零遗漏关键：快照开始前记录 outbox 水位 seq0 并持久化；
seq0 之后的全部变更由 DeltaSync 重放，与快照重叠部分幂等。
"""

from __future__ import annotations

import json
import logging
import time
from typing import Optional

from .ratelimit import TokenBucket
from .store import DeadLetterStore
from .tracker import DeltaSync

log = logging.getLogger(__name__)

SNAPSHOT_CKPT_KEY = "snapshot.state"


class SnapshotMigrator:
    def __init__(self, source: DeadLetterStore, target: DeadLetterStore,
                 chunk_size: int = 2000,
                 rate_limiter: Optional[TokenBucket] = None):
        self.source = source
        self.target = target
        self.chunk_size = chunk_size
        self.rate_limiter = rate_limiter

    def _load_state(self) -> dict:
        raw = self.target.load_checkpoint(SNAPSHOT_CKPT_KEY)
        return json.loads(raw) if raw else {}

    def _save_state(self, state: dict) -> None:
        self.target.save_checkpoint(SNAPSHOT_CKPT_KEY, json.dumps(state))

    def copy_snapshot(self) -> int:
        """分块拷贝存量数据，可断点续传。返回本次拷贝条数。"""
        state = self._load_state()
        if "seq0" not in state:
            # 首次启动：固定 outbox 水位，之后的变更走增量
            state = {"seq0": self.source.max_outbox_seq(), "last_id": "", "done": False}
            self._save_state(state)
        if state.get("done"):
            log.info("快照已完成，跳过")
            return 0

        copied = 0
        last_id = state["last_id"]
        started = time.monotonic()
        while True:
            chunk = self.source.scan_chunk(last_id, self.chunk_size)
            if not chunk:
                break
            if self.rate_limiter is not None:
                self.rate_limiter.acquire(len(chunk))
            self.target.upsert_many(chunk, track=False)
            copied += len(chunk)
            last_id = chunk[-1].record_id
            state["last_id"] = last_id
            self._save_state(state)
            log.info("快照进度 last_id=%s 本次已拷=%d", last_id, copied)

        state["done"] = True
        self._save_state(state)
        elapsed = time.monotonic() - started
        rate = copied / elapsed if elapsed > 0 else 0.0
        log.info("快照完成：%d 条，耗时 %.1fs（%.0f 条/秒）", copied, elapsed, rate)
        return copied

    def run(self, catch_up: bool = True) -> dict:
        """完整迁移：快照 + delta 追平。返回统计信息。"""
        started = time.monotonic()
        copied = self.copy_snapshot()
        replayed = 0
        if catch_up:
            delta = DeltaSync(self.source, self.target)
            delta.sync_until_caught_up()
            replayed = delta._last_applied()
        return {
            "snapshot_copied": copied,
            "delta_replayed_events": replayed,
            "elapsed_sec": round(time.monotonic() - started, 3),
            "source_count": self.source.count(),
            "target_count": self.target.count(),
        }
