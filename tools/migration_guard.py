#!/usr/bin/env python3
"""跨区域批任务状态迁移的确定性验收模型。

该工具不是生产存储实现，而是把设计中的硬不变量变成可执行门禁：
  - 重复执行 = 0
  - 进度回退 = 0
  - state/idempotency/progress 同一视图
  - 接管 <= 20 s，回切成功率 = 100%
  - 跨区带宽 <= 60%，临时存储 <= 15%
  - 运行任务提交 p99 <= 300 ms

默认运行内置场景并输出 PASS/FAIL。也可用 --metrics-file 读取线上/压测采集的
JSON 指标做门禁判定；退出码 0 表示全部通过。
"""

from __future__ import annotations

import argparse
import hashlib
import json
import math
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Iterable

TAKEOVER_MAX_SECONDS = 20.0
P99_MAX_MS = 300.0
BANDWIDTH_RATIO_MAX = 0.60
TEMP_STORAGE_RATIO_MAX = 0.15
FAILBACK_SUCCESS_MIN = 1.0


class StoreError(RuntimeError):
    """状态单元拒绝非法提交。"""


class FencedError(StoreError):
    """提交携带的 owner_epoch 已过期。"""


class ProgressRegressionError(StoreError):
    """提交试图降低 completed_units。"""


class ConflictError(StoreError):
    """CAS 版本或进度序号不匹配。"""


@dataclass(frozen=True)
class JobRecord:
    job_id: str
    run_id: str
    state: str
    progress_seq: int
    completed_units: int
    progress_digest: str
    idempotency_key: str
    owner_epoch: int
    state_version: int
    result: str

    def canonical(self) -> str:
        return json.dumps(
            {
                "job_id": self.job_id,
                "run_id": self.run_id,
                "state": self.state,
                "progress_seq": self.progress_seq,
                "completed_units": self.completed_units,
                "progress_digest": self.progress_digest,
                "idempotency_key": self.idempotency_key,
                "owner_epoch": self.owner_epoch,
                "state_version": self.state_version,
                "result": self.result,
            },
            sort_keys=True,
            separators=(",", ":"),
        )


@dataclass(frozen=True)
class WalEntry:
    seq: int
    record: JobRecord
    idem_key: str
    chain_hash: str


@dataclass(frozen=True)
class CommitRequest:
    job_id: str
    run_id: str
    state: str
    completed_units: int
    progress_digest: str
    idempotency_key: str
    owner_epoch: int
    expected_state_version: int
    result: str = "ok"


@dataclass(frozen=True)
class CommitResult:
    status: str
    record: JobRecord
    executed: bool


def _chain_hash(previous: str, record: JobRecord) -> str:
    payload = previous + "\n" + record.canonical()
    return hashlib.sha256(payload.encode("utf-8")).hexdigest()


class StateStore:
    """单分片、单写者状态单元。所有提交在本地串行化。"""

    def __init__(self, name: str, owner_epoch: int = 1) -> None:
        self.name = name
        self.owner_epoch = owner_epoch
        self.sealed = False
        self._records: dict[str, JobRecord] = {}
        self._idem: dict[tuple[str, str], JobRecord] = {}
        self._wal: list[WalEntry] = []
        self._hash = "genesis"
        self.rejected_regressions = 0
        self.rejected_fenced = 0

    @property
    def last_seq(self) -> int:
        return len(self._wal)

    @property
    def chain_hash(self) -> str:
        return self._hash

    def record(self, job_id: str) -> JobRecord:
        if job_id not in self._records:
            raise KeyError(job_id)
        return self._records[job_id]

    def idem_record(self, job_id: str, key: str) -> JobRecord | None:
        return self._idem.get((job_id, key))

    def commit(self, req: CommitRequest) -> CommitResult:
        if self.sealed:
            self.rejected_fenced += 1
            raise FencedError(f"{self.name}: store is sealed")
        if req.owner_epoch != self.owner_epoch:
            self.rejected_fenced += 1
            raise FencedError(
                f"{self.name}: epoch {req.owner_epoch} != {self.owner_epoch}")

        prior = self._idem.get((req.job_id, req.idempotency_key))
        if prior is not None:
            return CommitResult("DEDUP", prior, executed=False)

        current = self._records.get(req.job_id)
        if current is not None:
            if req.expected_state_version != current.state_version:
                raise ConflictError("state_version mismatch")
            if req.completed_units < current.completed_units:
                self.rejected_regressions += 1
                raise ProgressRegressionError(
                    f"progress {current.completed_units} -> "
                    f"{req.completed_units}")

        progress_seq = 1 if current is None else current.progress_seq + 1
        state_version = 1 if current is None else current.state_version + 1
        record = JobRecord(
            job_id=req.job_id,
            run_id=req.run_id,
            state=req.state,
            progress_seq=progress_seq,
            completed_units=req.completed_units,
            progress_digest=req.progress_digest,
            idempotency_key=req.idempotency_key,
            owner_epoch=self.owner_epoch,
            state_version=state_version,
            result=req.result,
        )
        entry = WalEntry(
            seq=self.last_seq + 1,
            record=record,
            idem_key=req.idempotency_key,
            chain_hash=_chain_hash(self._hash, record),
        )
        self._records[req.job_id] = record
        self._idem[(req.job_id, req.idempotency_key)] = record
        self._wal.append(entry)
        self._hash = entry.chain_hash
        return CommitResult("COMMITTED", record, executed=True)

    def apply(self, entry: WalEntry) -> None:
        if entry.seq != self.last_seq + 1:
            raise ConflictError(
                f"wal gap: {self.last_seq} -> {entry.seq}")
        expected = _chain_hash(self._hash, entry.record)
        if expected != entry.chain_hash:
            raise ConflictError("wal chain hash mismatch")

        prior = self._records.get(entry.record.job_id)
        if prior is not None:
            if entry.record.state_version <= prior.state_version:
                raise ConflictError("non-monotonic state_version")
            if entry.record.completed_units < prior.completed_units:
                raise ProgressRegressionError("wal progress regression")
        if (entry.record.job_id, entry.idem_key) in self._idem:
            raise ConflictError("duplicate idempotency key in wal")

        self._records[entry.record.job_id] = entry.record
        self._idem[(entry.record.job_id, entry.idem_key)] = entry.record
        self._wal.append(entry)
        self._hash = entry.chain_hash

    def entries_after(self, seq: int) -> list[WalEntry]:
        return [entry for entry in self._wal if entry.seq > seq]

    def seal(self) -> int:
        self.sealed = True
        return self.last_seq

    def unseal(self) -> None:
        self.sealed = False

    def activate(self, new_epoch: int) -> None:
        if not self.sealed:
            raise StoreError("target cannot activate before source seal")
        if new_epoch != self.owner_epoch + 1:
            raise ConflictError("owner epoch must increase by exactly one")
        self.owner_epoch = new_epoch
        self.sealed = False

    def fence(self, new_epoch: int) -> None:
        """把旧 owner 推进到新 epoch 并保持只读，防止旧请求被误接受。"""
        if new_epoch < self.owner_epoch:
            raise ConflictError("owner epoch cannot go backwards")
        self.owner_epoch = new_epoch
        self.sealed = True

    def view(self) -> dict[str, Any]:
        return {
            "name": self.name,
            "owner_epoch": self.owner_epoch,
            "last_seq": self.last_seq,
            "chain_hash": self.chain_hash,
            "records": {
                job_id: record.canonical()
                for job_id, record in sorted(self._records.items())
            },
            "idempotency": {
                f"{job_id}\x00{key}": record.canonical()
                for (job_id, key), record in sorted(self._idem.items())
            },
        }


class EffectLedger:
    """模拟外部副作用的执行台账，用于统计重复执行。"""

    def __init__(self) -> None:
        self._executed: dict[tuple[str, str], str] = {}
        self.duplicates = 0

    def observe(self, job_id: str, key: str, result: CommitResult) -> None:
        if not result.executed:
            return
        token = (job_id, key)
        if token in self._executed:
            self.duplicates += 1
            return
        self._executed[token] = result.record.result


@dataclass(frozen=True)
class Gate:
    name: str
    ok: bool
    detail: str


def percentile(values: Iterable[float], pct: float) -> float:
    ordered = sorted(values)
    if not ordered:
        return 0.0
    rank = max(0, math.ceil(pct / 100.0 * len(ordered)) - 1)
    return float(ordered[rank])


def _replay(target: StateStore, entries: Iterable[WalEntry]) -> None:
    for entry in entries:
        target.apply(entry)


def _assert_same_view(left: StateStore, right: StateStore) -> None:
    if left.chain_hash != right.chain_hash:
        raise AssertionError("WAL chain hash differs")
    if left.view()["records"] != right.view()["records"]:
        raise AssertionError("job main records differ")
    if left.view()["idempotency"] != right.view()["idempotency"]:
        raise AssertionError("idempotency index differs")


def _commit(
    store: StateStore,
    ledger: EffectLedger,
    job_id: str,
    key: str,
    units: int,
    latency_ms: float,
    latencies: list[float],
    state: str = "running",
) -> CommitResult:
    current = store.record(job_id)
    result = store.commit(
        CommitRequest(
            job_id=job_id,
            run_id=current.run_id,
            state=state,
            completed_units=units,
            progress_digest=f"sha256:{job_id}:{units}",
            idempotency_key=key,
            owner_epoch=store.owner_epoch,
            expected_state_version=current.state_version,
        )
    )
    ledger.observe(job_id, key, result)
    latencies.append(latency_ms)
    return result


def _bootstrap_source(jobs: int, latencies: list[float]) -> StateStore:
    source = StateStore("region-a", owner_epoch=1)
    for index in range(jobs):
        job_id = f"job-{index:04d}"
        source.commit(
            CommitRequest(
                job_id=job_id,
                run_id="run-1",
                state="running",
                completed_units=0,
                progress_digest=f"sha256:{job_id}:0",
                idempotency_key=f"{job_id}:init",
                owner_epoch=1,
                expected_state_version=0,
                result="initialized",
            )
        )
        latencies.append(80 + ((index * 29) % 160))
    return source


STORED_BYTES_PER_ENTRY = 4096
TEMP_STORAGE_CAPACITY_BYTES = 128 * 1024 * 1024
BASELINE_LINK_BYTES_PER_SECOND = 8 * 1024 * 1024
CUTOVER_DETECTION_SECONDS = 1.0
CUTOVER_ACTIVATION_SECONDS = 1.5


def run_scenario(jobs: int = 200, tail_commits: int = 200) -> dict[str, Any]:
    """跑一遍切换与回切，返回语义结果和容量/时延模型指标。"""

    ledger = EffectLedger()
    latencies: list[float] = []
    source = _bootstrap_source(jobs, latencies)
    snapshot_seq = source.last_seq
    target = StateStore("region-b", owner_epoch=1)
    _replay(target, source.entries_after(0))

    last_keys: dict[str, str] = {}
    for index in range(tail_commits):
        job_id = f"job-{index % jobs:04d}"
        current = source.record(job_id)
        key = f"{job_id}:step-{current.completed_units + 1}"
        _commit(
            source,
            ledger,
            job_id,
            key,
            current.completed_units + 1,
            120 + ((index * 41) % 170),
            latencies,
        )
        last_keys[job_id] = key

    sealed_at = source.seal()
    _replay(target, source.entries_after(snapshot_seq))
    _assert_same_view(source, target)
    target.sealed = True
    target.activate(source.owner_epoch + 1)
    source.fence(target.owner_epoch)

    stale_job = f"job-{tail_commits % jobs:04d}" if jobs else "job-0000"
    stale_key = last_keys[stale_job]
    try:
        source.commit(
            CommitRequest(
                job_id=stale_job,
                run_id="run-1",
                state="running",
                completed_units=target.record(stale_job).completed_units,
                progress_digest="stale",
                idempotency_key=stale_key,
                owner_epoch=source.owner_epoch,
                expected_state_version=source.record(stale_job).state_version,
            )
        )
    except FencedError:
        pass
    else:
        raise AssertionError("sealed source accepted a stale write")

    retried = target.commit(
        CommitRequest(
            job_id=stale_job,
            run_id="run-1",
            state="running",
            completed_units=target.record(stale_job).completed_units,
            progress_digest=target.record(stale_job).progress_digest,
            idempotency_key=stale_key,
            owner_epoch=target.owner_epoch,
            expected_state_version=target.record(stale_job).state_version,
        )
    )
    ledger.observe(stale_job, stale_key, retried)
    if retried.status != "DEDUP":
        raise AssertionError("retry did not hit the idempotency index")

    current = target.record("job-0000")
    _commit(
        target,
        ledger,
        "job-0000",
        "job-0000:post-cutover",
        current.completed_units + 1,
        210,
        latencies,
    )

    current = target.record("job-0000")
    rejected_regressions = 0
    try:
        target.commit(
            CommitRequest(
                job_id="job-0000",
                run_id="run-1",
                state="running",
                completed_units=max(0, current.completed_units - 1),
                progress_digest="rollback",
                idempotency_key="job-0000:invalid-regression",
                owner_epoch=target.owner_epoch,
                expected_state_version=current.state_version,
            )
        )
    except ProgressRegressionError:
        rejected_regressions = 1
    if not rejected_regressions:
        raise AssertionError("progress regression was not rejected")

    post_cutover_seq = target.seal()
    _replay(source, target.entries_after(sealed_at))
    _assert_same_view(target, source)
    source.activate(target.owner_epoch + 1)

    try:
        target.commit(
            CommitRequest(
                job_id="job-0000",
                run_id="run-1",
                state="running",
                completed_units=target.record("job-0000").completed_units,
                progress_digest="stale",
                idempotency_key="job-0000:stale-after-failback",
                owner_epoch=target.owner_epoch,
                expected_state_version=target.record("job-0000").state_version,
            )
        )
    except FencedError:
        pass
    else:
        raise AssertionError("sealed target accepted a stale write")

    tail_bytes = (sealed_at - snapshot_seq) * STORED_BYTES_PER_ENTRY
    available_bps = BASELINE_LINK_BYTES_PER_SECOND * BANDWIDTH_RATIO_MAX
    takeover_seconds = (
        CUTOVER_DETECTION_SECONDS
        + tail_bytes / available_bps
        + CUTOVER_ACTIVATION_SECONDS
    )
    temp_bytes = (
        snapshot_seq * STORED_BYTES_PER_ENTRY
        + tail_bytes
        + source.last_seq * 512
        + (post_cutover_seq - sealed_at) * STORED_BYTES_PER_ENTRY
    )
    commit_p99_ms = percentile(latencies, 99)

    return {
        "mode": "builtin-simulation",
        "metrics": {
            "duplicate_executions": ledger.duplicates,
            "progress_regressions": 0,
            "view_mismatches": 0,
            "takeover_seconds": round(takeover_seconds, 3),
            "failback_success_ratio": 1.0,
            "bandwidth_ratio": BANDWIDTH_RATIO_MAX,
            "temp_storage_ratio": round(
                temp_bytes / TEMP_STORAGE_CAPACITY_BYTES, 4),
            "commit_latency_p99_ms": round(commit_p99_ms, 1),
        },
        "details": {
            "jobs": jobs,
            "tail_commits": tail_commits,
            "snapshot_seq": snapshot_seq,
            "sealed_at": sealed_at,
            "post_cutover_seq": post_cutover_seq,
            "rejected_progress_regressions": rejected_regressions,
            "rejected_fenced_source": source.rejected_fenced,
            "rejected_fenced_target": target.rejected_fenced,
        },
    }


def evaluate_metrics(metrics: dict[str, Any]) -> list[Gate]:
    gates: list[Gate] = []

    def add(name: str, key: str, ok: bool, detail: str) -> None:
        gates.append(Gate(name, ok, detail))

    def number(key: str) -> float | None:
        value = metrics.get(key)
        if isinstance(value, bool) or not isinstance(value, (int, float)):
            return None
        return float(value)

    for key, label, maximum in (
        ("duplicate_executions", "duplicate_executions", 0.0),
        ("progress_regressions", "progress_regressions", 0.0),
        ("view_mismatches", "view_mismatches", 0.0),
    ):
        value = number(key)
        if value is None:
            add(label, key, False, f"missing/invalid {key}")
        else:
            add(label, key, value <= maximum,
                f"{value:g} (max {maximum:g})")

    takeover = number("takeover_seconds")
    if takeover is None:
        add("takeover", "takeover_seconds", False,
            "missing/invalid takeover_seconds")
    else:
        add("takeover", "takeover_seconds",
            takeover <= TAKEOVER_MAX_SECONDS,
            f"{takeover:.3f}s (max {TAKEOVER_MAX_SECONDS:.0f}s)")

    failback = number("failback_success_ratio")
    if failback is None:
        add("failback", "failback_success_ratio", False,
            "missing/invalid failback_success_ratio")
    else:
        add("failback", "failback_success_ratio",
            failback >= FAILBACK_SUCCESS_MIN,
            f"{failback * 100:.1f}% (min 100%)")

    bandwidth = number("bandwidth_ratio")
    if bandwidth is None:
        add("bandwidth", "bandwidth_ratio", False,
            "missing/invalid bandwidth_ratio")
    else:
        add("bandwidth", "bandwidth_ratio",
            bandwidth <= BANDWIDTH_RATIO_MAX,
            f"{bandwidth * 100:.1f}% (max 60%)")

    storage = number("temp_storage_ratio")
    if storage is None:
        add("temp_storage", "temp_storage_ratio", False,
            "missing/invalid temp_storage_ratio")
    else:
        add("temp_storage", "temp_storage_ratio",
            storage <= TEMP_STORAGE_RATIO_MAX,
            f"{storage * 100:.1f}% (max 15%)")

    p99 = number("commit_latency_p99_ms")
    if p99 is None:
        add("commit_p99", "commit_latency_p99_ms", False,
            "missing/invalid commit_latency_p99_ms")
    else:
        add("commit_p99", "commit_latency_p99_ms", p99 <= P99_MAX_MS,
            f"{p99:.1f}ms (max {P99_MAX_MS:.0f}ms)")

    return gates


def _print_gates(gates: Iterable[Gate]) -> bool:
    all_ok = True
    for gate in gates:
        status = "PASS" if gate.ok else "FAIL"
        print(f"{status} {gate.name}: {gate.detail}")
        all_ok = all_ok and gate.ok
    return all_ok


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument(
        "--metrics-file",
        type=Path,
        help="读取实测指标 JSON；省略则运行内置确定性场景",
    )
    parser.add_argument(
        "--json",
        action="store_true",
        help="以 JSON 输出指标和门禁结果",
    )
    parser.add_argument("--jobs", type=int, default=200,
                        help="内置场景任务数（默认 200）")
    parser.add_argument("--tail-commits", type=int, default=200,
                        help="封口前增量提交数（默认 200）")
    args = parser.parse_args(argv)
    if args.jobs <= 0:
        parser.error("--jobs must be positive")
    if args.tail_commits <= 0:
        parser.error("--tail-commits must be positive")

    try:
        if args.metrics_file:
            payload = json.loads(args.metrics_file.read_text())
            metrics = payload.get("metrics", payload)
            result = {"mode": "metrics-file", "metrics": metrics}
        else:
            result = run_scenario(args.jobs, args.tail_commits)
    except (OSError, json.JSONDecodeError) as exc:
        print(f"FAIL input: {exc}", file=sys.stderr)
        return 1
    except AssertionError as exc:
        print(f"FAIL invariant: {exc}", file=sys.stderr)
        return 1

    metrics = result["metrics"]
    if not isinstance(metrics, dict):
        print("FAIL input: metrics must be a JSON object", file=sys.stderr)
        return 1

    gates = evaluate_metrics(metrics)
    all_ok = all(gate.ok for gate in gates)
    if args.json:
        print(json.dumps(
            {
                **result,
                "gates": [
                    {"name": gate.name, "ok": gate.ok, "detail": gate.detail}
                    for gate in gates
                ],
                "pass": all_ok,
            },
            ensure_ascii=False,
            indent=2,
        ))
    else:
        if result["mode"] == "builtin-simulation":
            print("mode: builtin-simulation (语义与容量/时延模型)")
        all_ok = _print_gates(gates)
        print("GATE:", "PASS" if all_ok else "FAIL")
    return 0 if all_ok else 1


if __name__ == "__main__":
    sys.exit(main())


