# M5 · 实时支付风控状态引擎示例：设计方案与演示剧本

| 项 | 内容 |
|---|---|
| 日期 | 2026-12-25 |
| 状态 | 作者已确认（2026-12-25），作为 M5 示例方案替代原 `examples/timeseries`（SC-63）；待 M1–M4 完成后实现 |
| 依据 | `docs/file-format.md`（FF §5.6、§6）、`docs/durability.md`（DU §2、§3、§4.4、§8.3、§9）、`docs/spec-closure.md`（SC-20、SC-53、SC-63）、`docs/cairnkv-design-overview-go.md`（§2、§5.3、§5.5、§6.1、§8）、`docs/research/DELIVERABLE-03-implementation-plan.md`（§4.2、§8、§9.3）、`options.go`、`errors.go` |
| 依赖约束 | 仅依赖根包 `cairnkv` 公开 API 与 `cairnkv-cli`，不得引用 `internal/*`（草案 §2、§5.5、SC-62） |

本方案用嵌入式单节点实时支付风控状态引擎作为 CairnKV 的 M5 上层示例（目录 `examples/fraud/`），在约 5 分钟的 5 幕终端演示中集中展示组提交、保序键布局、缓存行分块布隆过滤器、墓碑回收背压和断电恢复。实时支付风控同时覆盖高并发写入、高未命中点查、按账户时间窗口范围扫描、告警二级索引原子更新和短窗口过期回收，不需要引入 SQL、大值分离或 v1 不提供的 `DeleteRange`。

文中所有键长、内存表占用估算、错误分类与指标名称均对齐仓库当前规格；压测负载比例、数据体量与时间窗口缩放属于预设演示参数，预期现象待 M5 实测验证，不作为实测性能结论。

---

## 1. 键编码方案

全部命名空间共用默认的字节序比较器 `DefaultComparer`（`bytes.Compare`）。键前缀使用短 ASCII 标识加 `|`（`0x7C`），便于用 `cairnkv-cli dump` 直接辨认；前缀之后全部采用固定宽度大端无符号整数（`uint64` 占 8 字节）或定长哈希，避免变长字符串转义，也消除 `acc_1` 排在 `acc_10` 之后的字典序错位。

### 1.1 命名空间与字节布局

| 命名空间 | 键字节布局 | 键长 | 值布局与估算大小 | 访问模式与用途 |
|---|---|---|---|---|
| 交易流水（正例） | `tx\|` + `acct:8B` + `ts_ms:8B` + `tx_id:8B` | 27 B | 紧凑二进制（金额、币种、商户、设备/卡摘要、风险标记），约 64 B | 按账户前缀范围扫描，统计 10 分钟交易频次与累计金额 |
| 交易流水（反例） | `ts\|` + `ts_ms:8B` + `acct:8B` + `tx_id:8B` | 27 B | 同上，约 64 B | 第 2 幕对照实验专用，展示时间前置引发的扫描读放大 |
| 过期索引 | `exp\|` + `ts_ms:8B` + `acct:8B` + `tx_id:8B` | 28 B | `event_id:8B`（8 B） | 后台清理协程按时间顺序扫描过期交易，再反查删除 `tx\|` 与 `dedup\|` |
| 告警二级索引 | `alert\|` + `ts_ms:8B` + `acct:8B` + `tx_id:8B` | 30 B | 规则号、窗口频次、窗口金额、处置动作，约 48 B | 触发风控规则时与 `tx\|` 同批原子写入，供按时间导出告警 |
| 幂等去重 | `dedup\|` + `event_id:8B` | 14 B | `tx_id:8B`（8 B） | 点查防止重复事件重复入账或重复计数，95% 以上未命中 |
| 设备/卡黑名单 | `bl\|dev\|` + `dev_id:8B` / `bl\|card\|` + `card_hash:16B` | 15 B / 24 B | 封禁原因码 + 加入时间戳，16 B | 点查拦截高危设备与盗刷卡，95% 以上未命中 |

### 1.2 半开区间推导与键布局对称性

`IterOptions` 采用半开区间 `[LowerBound, UpperBound)`。查询账户 `A` 在 `[start, end]` 毫秒内的流水时，直接拼出两个 19 字节前缀作为边界：

- `LowerBound = "tx|" || BE64(A) || BE64(start)`
- `UpperBound = "tx|" || BE64(A) || BE64(end + 1)`（当 `end == math.MaxUint64` 时，上界改用 `"tx|" || BE64(A + 1)`；`A == math.MaxUint64` 时改用 `"tx}"` 即前缀末字节加一）

在 `bytes.Compare` 下，前缀相同的 27 字节完整键严格大于 19 字节前缀，因此 `[LowerBound, UpperBound)` 精确包含所有 `ts_ms ∈ [start, end]` 的记录，且不会滑入下一账户。同时，同一账户的记录共享至少 11 字节公共前缀，便于 M2 的 SSTable 数据块前缀压缩。

这里存在一处刻意的对称设计：`ts|` 作为在线按账户风控查询的反例会造成严重的无效扫描（必须扫完时间窗内全部活跃账户再在应用层过滤），但同一套“时间前置”结构用于 `exp|` 后，恰恰是后台全局过期清理的最优布局。由于 CairnKV v1 不提供 `DeleteRange`，清理协程若直接扫 `tx|` 必须遍历全库活跃账户；通过 `exp|` 维护时间顺序索引，就能以单次顺序前缀扫描 `exp|[0, cutoff)` 精准定位待删记录。

### 1.3 批次占用与上限核对（DU §2.5、SC-53）

按内存表占用估算公式 `footprint(batch) = Σ(len(key) + len(value) + 128)` 核算：

- 单笔正常交易批写包含 `dedup|`（150 B）、`tx|`（219 B）、`exp|`（164 B），共 533 B；触发告警时追加 `alert|`（206 B），共 739 B。
- 后台过期清理每删除 1 笔交易写 3 条空值墓碑（`tx|` 155 B、`exp|` 156 B、`dedup|` 142 B），共 453 B；每批上限设为 1,000 笔，批次占用约 442 KiB，远低于默认 `MemTableSize / 2`（2 MiB）的 `ErrBatchTooLarge` 门槛，单键长度也远小于 64 KiB 的 `ErrKeyTooLarge` 上限。

---

## 2. 业务流与引擎能力映射

整个示例只调用根包 `cairnkv` 公开 API。前台每到达一笔支付事件，按固定四步完成判定与落盘；后台并行运行快照对账、过期清理和故障收敛三类逻辑。

### 2.1 前台单笔支付判定

1. **幂等与黑名单点查**：依次调用 `Get` 查询 `dedup|<event_id>`、`bl|dev|<dev_id>`、`bl|card|<card_hash>`。命中 `dedup|` 直接返回已有 `tx_id`；命中黑名单直接拦截。正常流量中 95% 以上三次点查均返回 `ErrNotFound`，查穿内存表进入 SSTable 层时，由 `FilterBitsPerKey = 10` 的缓存行分块布隆过滤器（FF §5.6，假阳性率约 1%）拦下绝大部分无效块读。
2. **滑动窗口范围扫描**：调用 `NewIter` 扫描 `[tx|<acct>|<now-10m>, tx|<acct>|<now+1>)`，流式累加账户在窗口内的交易频次、累计金额和独立商户数，迭代结束后立即 `Close()` 释放读状态引用。
3. **规则判定**：在应用层按频次阈值（例如 10 分钟超过 20 笔）或金额阈值判断是否存在高频刷单或盗刷异常，不产生额外磁盘 I/O。
4. **单批次原子落盘**：把 `dedup|`、`tx|`、`exp|`（以及触发风控时的 `alert|`）放入同一个 `Batch`，调用 `Apply(batch, &WriteOptions{Sync: SyncGroupCommit})`。整批共享连续序号，在组提交 `fsync` 成功后一起对读者可见（DU §2.3 INV-7），避免出现流水落盘但告警索引缺失的半状态。

### 2.2 后台三类并发任务

- **一致性对账与 Checkpoint（`NewSnapshot`）**：对账协程持 `db.NewSnapshot()` 扫描 `alert|` 与 `tx|` 生成审计快照，期间前台写入不阻塞。正常路径用完立即调用 `snap.Release()`；第 4 幕演示中会故意持有 15 秒，用来观测快照钉住合并水位（DU §4.4）并推高 `SAPinned` 的效果。
- **滑动窗口过期回收（墓碑驱动 Compaction）**：清理协程定期扫描 `exp|[0, now - window)`，从 `exp|` 值中读出 `event_id`，每累计 1,000 笔组装一个 `Batch` 批量 `Delete` 对应的 `tx|`、`exp|`、`dedup|`，由 Leveled Compaction 在合并时安全丢弃旧版本与墓碑。
- **过载背压分级与毒化收敛**：主风控写入使用 `WriteOptions{OnStall: StallBlock}`，在 L0 触发停写（DU §3.3 ST-2）时等待合并恢复；旁路影子写入或压测探针使用 `StallReturnError`，停写时立即收到 `ErrWriteStall`（在写 WAL 之前判定，批次绝不半生效，DU §2.4 INV-8）。若底层 `fsync` 或 WAL 写入失败，引擎进入毒化状态（DU §9 PS-1/PS-2），`EventListener.Poisoned` 触发一次告警，后续全部 API 返回 `ErrEnginePoisoned`，风控进程执行 `Close()` 释放 `LOCK` 后重新 `Open()` 恢复。

---

## 3. 预设演示数据模型

以下数值用于 M5 压测与演示脚本的默认配置，可在不同机器上按磁盘吞吐缩放并发度：

- **预置底库**：启动演示前写入 50 万条黑名单（设备 30 万 + 卡号 20 万）和 100 万条历史 `dedup|` 记录，调用 `Flush()` 和全库 `Compact(nil, nil)` 落入 L1/L2 SSTable，确保第 3 幕未命中点查真正经过磁盘层布隆过滤器。
- **实时流量画像**：10 万活跃账户（5% 热点账户承担 50% 流量，Zipf 分布），另设 200 个异常账户持续发起高频交易触发刷单规则；流量配比为 94% 正常交易、3% 重复事件、2% 触发风控告警、1% 命中黑名单。
- **可调时间窗口**：默认业务窗口为 10 分钟；第 4 幕现场演示通过 `--window=30s` 压缩窗口，在 1 分钟内完整呈现写入堆积、墓碑生成、背压停写与空间回落。

---

## 4. 5 幕终端演示剧本（约 5 分钟）

演示不构建 Web 前端，由主终端运行风控程序与内置终端看板（实时读取 `db.Metrics()` 和 `EventListener.CommitGroup` 回调），副终端执行 `kill -9` 与 `cairnkv-cli` 命令。

| 幕次 | 时长 | 核心变量 | 观测指标（对齐 `Metrics` / 回调） | 预期现象（待 M5 实测验证） |
|---|---|---|---|---|
| 1. 稳态写入与同步档位 | 60 秒 | `SyncAlways` / `SyncGroupCommit` / `NoSync` | 吞吐、P99、`WALSyncCount`、`CommitGroupInfo.Batches` | 组提交显著降低 `fsync` 次数，同时维持与 `SyncAlways` 相同的崩溃持久性 |
| 2. 键布局扫描对比 | 60 秒 | `tx\|` 目录 vs `ts\|` 目录 | `ReadAmpBytes`、`BytesReadUser`、应用层丢弃条目数 | `tx\|` 仅扫单账户少量数据块，`ts\|` 读字节数与延迟高出一个量级以上 |
| 3. 布隆过滤器开关 | 60 秒 | `FilterBitsPerKey = 0` vs `10` | 点查 P99、`ReadAmpBytes`（过滤器假阳性分项） | 开启 10 bits/key 后不存在键的无效块读大幅下降 |
| 4. 突发写、长快照与背压 | 75 秒 | `--window=30s` + 15 秒长快照 + 影子写 `StallReturnError` | `SAPinned`、`TombstoneCount`、`WriteStallCount`、`DiskUsageBytes`、RUM 曲线 | 长快照钉住空间，L0 达阈值触发 `ErrWriteStall`；释放后合并回收空间 |
| 5. `kill -9` 断电恢复与校验 | 60 秒 | `SyncGroupCommit` 下硬杀进程（附加可选毒化演练） | `RecoveryNanos`、`RecoveryRecordsReplayed`、`WALTornTailBytes`、`cairnkv-cli check --full` | 已确认交易与 `alert\|` 零丢失且成对完整，残尾自动截断，全量校验通过 |

### 第 1 幕：稳态写入与同步档位对比

以 32–64 个并发写入协程驱动同一组支付事件流，每 15–20 秒依次切换 `WriteOptions.Sync`：先跑 `SyncAlways`（AP-2，每批独占一次 `fsync`），再切 `SyncGroupCommit`（AP-1，观察 `CommitGroupInfo.Batches` 上升与 `WALSyncCount` 下降），最后切 `NoSync`（AP-3）展示只写内核页缓存时的吞吐上限。讲解要点：`SyncGroupCommit` 与 `SyncAlways` 提供同等崩溃持久性（均在 `fsync` 返回后确认并可见，DU §2.1、§2.3），而 `NoSync` 进程崩溃不丢、系统断电可能丢（DU §2.2）。

### 第 2 幕：正反键布局对比范围扫描读放大

把同一批 10 分钟交易流水分别写入两个独立数据目录（分别使用 `tx|` 与 `ts|` 编码），停止写入后执行 `Flush()` 落盘并配置相同 `BlockCacheSize`。随后对两个目录运行相同的按账户 10 分钟窗口扫描负载，看板并排展示 `ReadAmpBytes`、扫描总条目数和命中条目数，直观说明键布局决定底层读放大。

### 第 3 幕：95% 以上未命中点查验证布隆过滤器分项收益

准备两个包含相同 50 万黑名单与 100 万历史 `dedup|` 的数据目录，均已 `Flush()` + `Compact(nil, nil)` 落至 L1/L2，并配置较小的 `BlockCacheSize` 避免读请求全部命中块缓存。唯一变量为建库时 `FilterBitsPerKey = 0` 对照默认值 `10`。运行 95% 以上不存在键的点查流量，对照 `ReadAmpBytes` 与点查 P99，并按 `DELIVERABLE-03` §8.1 明确把收益归因于“过滤器假阳性导致的无效块读”分项。

### 第 4 幕：突发流量、长快照与短窗口墓碑回收背压

启用 `--window=30s` 过期清理与突发写入，同时在终端看板触发一个持有 15 秒的 `Snapshot` 模拟慢对账任务：

1. 快照持有期间合并水位被钉住（DU §4.4），过期墓碑暂时无法物理丢弃，`TombstoneCount`、`SAPinned` 与 `DiskUsageBytes` 同步攀升。
2. 突发写入叠加墓碑把 L0 文件数推过 `L0SlowdownWritesTrigger`（8，每组延迟 1 ms，ST-3）和 `L0StopWritesThreshold`（12，停写，ST-2）。主风控写（`StallBlock`）阻塞等待，低优先级影子写（`StallReturnError`）立刻收到 `ErrWriteStall`，看板上的 `WriteStallCount` 与 `WriteStallNanos` 跳升。
3. 15 秒后释放快照，Leveled Compaction 消化 L0 积压并回收墓碑，`SAPinned` 归零，`DiskUsageBytes` 与 `space_amp` 回落，`write_amp` / `write_amp_lsm` 曲线收敛。

### 第 5 幕：现场 `kill -9` 崩溃恢复与一致性核验

在 32 并发 `SyncGroupCommit` 写入中，客户端每收到一次 `Apply() == nil`，就把 `(tx_id, alerted)` 追加到独立校验日志。演示现场在副终端对风控进程执行 `kill -9`，随即重启并重新 `Open`：

1. 看板输出 `RecoveryNanos`、`RecoveryRecordsReplayed`，若最后一个 WAL 存在崩溃残尾，则显示 `Warning` 回调中的 `WALTornTailBytes`（DU §8.3 I-1，只截断未同步残尾，已同步区域损坏报 `ErrCorruption`）。
2. 校验程序核对外部日志，验证每一笔已确认交易的 `tx|`、`dedup|`、`exp|` 与触发风控时的 `alert|` 全部存在且成对一致（验证原子 `Batch` 与前缀一致性 PC-1）。
3. 现场运行 `cairnkv-cli check --full <dir>` 校验全部 9 项结构与全块校验和不变量（D03 §9.3），再用 `cairnkv-cli dump <last.wal>` 展示真实 WAL chunk 的 `syncOffset` 与批次载荷。
4. 可选附加演练（约 30 秒）：通过内存 VFS 故障注入触发一次 `fsync` 错误，验证引擎进入毒化态并向后续全部调用返回 `ErrEnginePoisoned`（DU §9 E1–E4），调用 `Close()` 释放 `LOCK` 后重新 `Open()` 恢复正常（E5–E6）。

---

## 5. 前置里程碑依赖清单

本示例在 M5 落地前依赖以下各里程碑能力：

- [ ] **M1**：`Open`、`Apply`、`Batch`、三档 `SyncMode`、组提交与 `EventListener`、毒化状态机、WAL 恢复与 `cairnkv-cli dump`
- [ ] **M2**：SSTable 前缀压缩数据块、10 bits/key 缓存行分块布隆过滤器、`NewIter`、`NewSnapshot`
- [ ] **M3**：Leveled Compaction、墓碑安全回收、L0 停写背压（`StallReturnError` / `ErrWriteStall`）与结构化 `Metrics()`
- [ ] **M4**：`cairnkv-cli check --full`（以及可选的 `cairnkv-server` / `cairnkv-client` 远程压测接入）
- [ ] **M5**：在 `examples/fraud/` 实现风控状态引擎、负载生成器、校验器与终端看板，验证只依赖根包 `cairnkv` 公开 API（通过 `test/arch`）
