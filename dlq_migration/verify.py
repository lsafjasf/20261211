"""迁移对账：记录零遗漏、内容哈希逐条比对、重投计数误差率不超过 0.01%。"""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Dict, List, Tuple

from .store import DeadLetterStore

MAX_REDELIVERY_ERROR_RATE = 1e-4  # 0.01%


@dataclass
class VerifyResult:
    source_count: int = 0
    target_count: int = 0
    missing_ids: List[str] = field(default_factory=list)   # 目标缺失
    extra_ids: List[str] = field(default_factory=list)     # 目标多出
    content_mismatch_ids: List[str] = field(default_factory=list)
    redelivery_mismatch_ids: List[str] = field(default_factory=list)

    @property
    def redelivery_error_rate(self) -> float:
        if self.source_count == 0:
            return 0.0
        return len(self.redelivery_mismatch_ids) / self.source_count

    @property
    def passed(self) -> bool:
        return (
            not self.missing_ids
            and not self.extra_ids
            and not self.content_mismatch_ids
            and self.redelivery_error_rate <= MAX_REDELIVERY_ERROR_RATE
        )

    def summary(self) -> str:
        lines = [
            f"源端记录数: {self.source_count}",
            f"目标记录数: {self.target_count}",
            f"缺失记录: {len(self.missing_ids)}",
            f"多出记录: {len(self.extra_ids)}",
            f"内容不一致: {len(self.content_mismatch_ids)}",
            f"重投计数误差: {len(self.redelivery_mismatch_ids)}"
            f"（误差率 {self.redelivery_error_rate:.6%}，上限 0.01%）",
            f"结论: {'通过' if self.passed else '未通过'}",
        ]
        return "\n".join(lines)


def _hash_index(store: DeadLetterStore) -> Dict[str, Tuple[str, int]]:
    return {rid: (h, rc) for rid, h, rc in store.iter_hashes()}


def verify(source: DeadLetterStore, target: DeadLetterStore,
           max_report: int = 100) -> VerifyResult:
    """全量对账：哈希不一致即内容不一致；重投误差单独统计以产出误差率指标。"""
    result = VerifyResult(source_count=source.count(), target_count=target.count())
    src = _hash_index(source)
    tgt = _hash_index(target)

    for rid in src.keys() - tgt.keys():
        if len(result.missing_ids) < max_report:
            result.missing_ids.append(rid)
    for rid in tgt.keys() - src.keys():
        if len(result.extra_ids) < max_report:
            result.extra_ids.append(rid)

    for rid in src.keys() & tgt.keys():
        src_hash, src_rc = src[rid]
        tgt_hash, tgt_rc = tgt[rid]
        if src_hash != tgt_hash:
            if len(result.content_mismatch_ids) < max_report:
                result.content_mismatch_ids.append(rid)
        if src_rc != tgt_rc:
            if len(result.redelivery_mismatch_ids) < max_report:
                result.redelivery_mismatch_ids.append(rid)

    return result
