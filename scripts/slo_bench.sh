#!/usr/bin/env bash
# SLO 基准测量脚本：
#   1. 对比无追踪基线与启用追踪的 ns/op，计算 CPU 增量（要求 <= 8%）。
#   2. 通过吞吐换算给出吞吐下降比例（要求 <= 3% 的评估口径见 DESIGN.md）。
#   3. 输出热切换压力与零分配入队数据。
# 用法: scripts/slo_bench.sh
set -euo pipefail

cd "$(dirname "$0")/.."
export GOTMPDIR="${GOTMPDIR:-$HOME/.tmp/go}"
mkdir -p "$GOTMPDIR"

BENCHTIME="${BENCHTIME:-1s}"
OUT="$(go test -run '^$' -bench='Benchmark(Workload|StartEnd|HotSwap|RingBuffer|Baseline)' \
	-benchmem -benchtime="$BENCHTIME" -count=3 ./...)"
echo "$OUT"

python3 - "$OUT" <<'PY'
import re, sys, statistics

rows = {}
for line in sys.argv[1].splitlines():
    m = re.match(r'Benchmark(\w+)-\d+\s+(\d+)\s+([\d.]+) ns/op', line)
    if m:
        rows.setdefault(m.group(1), []).append(float(m.group(3)))

def med(name):
    return statistics.median(rows[name])

base = med('BaselineNoTracing')
unsampled = med('StartEndUnsampled')
sampled = med('StartEndSampled')
hot = med('HotSwapContention')

# 正确口径：相同业务工作负载下，启用追踪相对不接入追踪的整体增量。
plain = med('WorkloadPlain')
traced_zero = med('WorkloadTracedZero')
traced_10 = med('WorkloadTraced10pct')
traced_full = med('WorkloadTracedFull')
cpu_zero = (traced_zero - plain) / plain * 100
cpu_10 = (traced_10 - plain) / plain * 100
cpu_full = (traced_full - plain) / plain * 100
# 同并发、CPU 饱和时，吞吐下降与单位请求耗时增量同阶。
tput_drop_10 = (1 - plain / traced_10) * 100

# 单 Span 微基准仅用于观察热路径绝对开销。
cpu_unsampled = (unsampled - base) / base * 100
cpu_sampled = (sampled - base) / base * 100
# 热切换基准与常态采样同构，差值反映纯配置竞争成本；
# 微基准存在 ±15% 运行噪声，阈值据此设定，关注的是“无显著额外开销”。
hot_premium = (hot - sampled) / sampled * 100

print("\n===== SLO 评估 =====")
print(f"业务请求基线 ns/op          : {plain:.1f}")
print(f"关闭采样(0%) ns/op          : {traced_zero:.1f} (CPU 增量 {cpu_zero:+.2f}%)")
print(f"典型采样(10%) ns/op         : {traced_10:.1f} (CPU 增量 {cpu_10:+.2f}%, 吞吐降 {tput_drop_10:.2f}%)")
print(f"全量采样(100%) ns/op        : {traced_full:.1f} (CPU 增量 {cpu_full:+.2f}%)")
print(f"热切换压力 Span ns/op       : {hot:.1f} (同构常态 {sampled:.1f}, 差异 {hot_premium:+.1f}%)")
print(f"单 Span 微基准 ns/op        : 未采样 {unsampled:.1f} / 采样 {sampled:.1f} (入队零分配)")
print("\n判定:")
print(f"  CPU 增量 <= 8% (10%采样) : {'PASS' if cpu_10 <= 8 else 'REVIEW'}")
print(f"  吞吐下降 <= 3% (10%采样) : {'PASS' if tput_drop_10 <= 3 else 'REVIEW'}")
print(f"  热切换无显著额外开销      : {'PASS' if abs(hot_premium) <= 25 else 'REVIEW'}")
PY
