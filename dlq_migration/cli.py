"""命令行入口：seed / migrate / verify / bench。"""

from __future__ import annotations

import argparse
import logging
import os
import random
import tempfile
import time

from .migrator import SnapshotMigrator
from .ratelimit import ConsumerThrottle, TokenBucket
from .store import DeadLetterStore, new_record
from .verify import verify

log = logging.getLogger("dlq_migration")


def seed(db_path: str, count: int, batch: int = 5000) -> None:
    """生成压测用死信数据（含保留期限/重投计数/来源标签）。"""
    store = DeadLetterStore(db_path)
    rng = random.Random(42)
    topics = ["orders", "payments", "inventory", "notify"]
    started = time.monotonic()
    for base in range(0, count, batch):
        recs = [
            new_record(
                record_id=f"dlq-{base + i:012d}",
                payload=os.urandom(64),
                retention_deadline=1_700_000_000 + rng.randint(0, 86400 * 30),
                redelivery_count=rng.randint(0, 20),
                source_labels={
                    "topic": topics[(base + i) % len(topics)],
                    "region": "cn-east",
                    "origin": f"consumer-group-{(base + i) % 7}",
                },
            )
            for i in range(min(batch, count - base))
        ]
        store.upsert_many(recs, track=False)
        log.info("seed 进度 %d/%d", min(base + batch, count), count)
    elapsed = time.monotonic() - started
    log.info("seed 完成：%d 条，耗时 %.1fs", count, elapsed)
    store.close()


def migrate(source_path: str, target_path: str, rate: float,
            consumer_baseline: float, consumer_factor: float) -> dict:
    source = DeadLetterStore(source_path)
    target = DeadLetterStore(target_path)
    throttle = ConsumerThrottle(consumer_baseline)
    applied = throttle.set_factor(consumer_factor)
    log.info("消费者限速 factor=%.2f（生效 %.0f 条/秒，不低于基线 50%%）",
             applied, throttle.effective_rate)
    limiter = TokenBucket(rate, burst=int(rate)) if rate > 0 else None
    stats = SnapshotMigrator(source, target, rate_limiter=limiter).run()
    source.close()
    target.close()
    return stats


def bench(count: int) -> None:
    """端到端基准：seed -> migrate -> verify，校验 15 分钟约束。"""
    tmp = tempfile.mkdtemp(prefix="dlq-bench-")
    src_path = os.path.join(tmp, "source.db")
    tgt_path = os.path.join(tmp, "target.db")
    log.info("基准目录 %s，数据量 %d", tmp, count)

    seed(src_path, count)

    started = time.monotonic()
    stats = migrate(src_path, tgt_path, rate=0,
                    consumer_baseline=20000, consumer_factor=0.5)
    migrate_elapsed = time.monotonic() - started

    source = DeadLetterStore(src_path)
    target = DeadLetterStore(tgt_path)
    result = verify(source, target)
    source.close()
    target.close()

    print(f"迁移耗时: {migrate_elapsed:.1f}s（约束 900s，"
          f"{'达标' if migrate_elapsed <= 900 else '超标'}）")
    print(f"迁移吞吐: {count / migrate_elapsed:,.0f} 条/秒")
    print(f"统计: {stats}")
    print(result.summary())


def main() -> None:
    logging.basicConfig(level=logging.INFO,
                        format="%(asctime)s %(levelname)s %(message)s")
    parser = argparse.ArgumentParser(prog="dlq_migration")
    sub = parser.add_subparsers(dest="cmd", required=True)

    p_seed = sub.add_parser("seed", help="生成压测数据")
    p_seed.add_argument("--db", required=True)
    p_seed.add_argument("--count", type=int, default=1_000_000)

    p_mig = sub.add_parser("migrate", help="执行迁移（快照+增量追平）")
    p_mig.add_argument("--source", required=True)
    p_mig.add_argument("--target", required=True)
    p_mig.add_argument("--rate", type=float, default=0,
                       help="迁移限速（条/秒），0 表示不限速")
    p_mig.add_argument("--consumer-baseline", type=float, default=20000)
    p_mig.add_argument("--consumer-factor", type=float, default=0.5)

    p_ver = sub.add_parser("verify", help="全量对账")
    p_ver.add_argument("--source", required=True)
    p_ver.add_argument("--target", required=True)

    p_bench = sub.add_parser("bench", help="端到端基准")
    p_bench.add_argument("--count", type=int, default=1_000_000)

    args = parser.parse_args()
    if args.cmd == "seed":
        seed(args.db, args.count)
    elif args.cmd == "migrate":
        stats = migrate(args.source, args.target, args.rate,
                        args.consumer_baseline, args.consumer_factor)
        print(stats)
    elif args.cmd == "verify":
        source = DeadLetterStore(args.source)
        target = DeadLetterStore(args.target)
        result = verify(source, target)
        print(result.summary())
        raise SystemExit(0 if result.passed else 1)
    elif args.cmd == "bench":
        bench(args.count)


if __name__ == "__main__":
    main()
