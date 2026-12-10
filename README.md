
# 稀疏文件布局重整

面向稀疏文件的区间（extent）存储引擎，支持布局重整（reorg）：空洞合并、
区间重叠写入与并发替换均不改变有效字节视图。

## 结构

- `sparsefile/layout.py` — 区间映射：排序不重叠的 HOLE/DATA 区间，
  覆盖 `[0, size)`；重叠替换先分裂再覆盖，相邻空洞永远合并。
- `sparsefile/store.py` — 追加式数据文件 + 每 4 KiB 块 CRC32 校验表；
  索引（区间表 + 校验表）原子落盘，负载全部走 `pread/pwrite`，
  RSS 与文件大小无关。
- `sparsefile/sparse_file.py` — `SparseFile`：`write`（原子替换任意
  重叠区间）、`punch_hole`、`read`、`verify`（精确定位损坏区间）、
  `sync/open`；写者优先 RWLock 保证交换不被饿死。
- `sparsefile/reorg.py` — 布局重整：快照区间表 → 把存活 DATA 段流式
  拷入新存储（合并相邻 DATA 段、丢弃死字节）→ 写锁内原子交换
  布局与文件。并发写入只会使该趟作废；增量缓存（append-only 存储
  上 `(data_off, length)` 键不变即内容不变）让重趟只拷增量，
  末趟持锁保证终止。全程读者从旧存储读取健康区段，零错误。

## 用法

```python
from sparsefile import SparseFile, reorganize

sf = SparseFile.create("vol")
sf.write(0, b"hello")
sf.write(1 << 40, b"far away")   # 中间是空洞，读作零
sf.punch_hole(0, 3)
sf.sync(); sf.close()

sf = SparseFile.open("vol")
bad = sf.verify()                # 损坏区间（文件坐标），空列表即健康
res = reorganize(sf)             # 重整；有效字节视图前后逐字节一致
```

## 验证

```
python3 -m unittest discover -s tests   # 16 个测试
python3 bench/bench_metrics.py          # 指标基准
```

实测指标（1 GiB 逻辑 / 260 MiB 存活 / ~7k 区间）：

- 合法字节一致率 100%（重整前后视图哈希相同，随机操作对拍模型）
- 错误区间定位准确率 100%（块级 CRC，损坏区间精确上报）
- 打开 0.006 s（预算 3 s）；峰值 RSS 48 MB（预算 128 MB）
- 重整吞吐 ≥ 同口径流式拷贝的 88%（实测中位比值约 1.0）
- 重整期间健康区段持续可读（十余万次并发读零错误）
