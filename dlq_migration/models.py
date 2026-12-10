"""死信记录数据模型。"""

from __future__ import annotations

import hashlib
import json
from dataclasses import dataclass, field
from typing import Dict


@dataclass
class DeadLetterRecord:
    """一条死信：负载 + 需随迁移搬迁的三类元数据。"""

    record_id: str
    payload: bytes
    retention_deadline: int  # 保留期限（epoch 秒，到期后允许清理）
    redelivery_count: int  # 重投计数
    source_labels: Dict[str, str] = field(default_factory=dict)  # 来源标签
    created_at: float = 0.0
    updated_at: float = 0.0

    def labels_json(self) -> str:
        return json.dumps(self.source_labels, sort_keys=True, ensure_ascii=False)

    def content_hash(self) -> str:
        """对迁移关心的全部字段做稳定哈希，用于逐条对账。"""
        h = hashlib.sha256()
        h.update(self.record_id.encode("utf-8"))
        h.update(b"\x00")
        h.update(self.payload)
        h.update(b"\x00")
        h.update(str(self.retention_deadline).encode("ascii"))
        h.update(b"\x00")
        h.update(str(self.redelivery_count).encode("ascii"))
        h.update(b"\x00")
        h.update(self.labels_json().encode("utf-8"))
        return h.hexdigest()
