# CairnKV 项目进度

> 跨会话的进度单一来源。**每个会话开始先读本文件；交付或会话结束前更新它，并和代码放在同一次提交里。**
> 本文件只记「做到哪了、下一步做什么」，不重复内容：设计决策见 `docs/spec-closure.md`，学习进度见 `learning/`，协作规则见 `AGENTS.md`。

## 1. 当前位置

- **阶段**：M1（WAL 与崩溃恢复过渡实现，DU §13）已完成全部代码实现、验证并推送至 `main`（`cc46963` 起）。
- **补课**：第 3 课已发，下一步核对作业，再补第 4 课。M1 其余待补课程为第 7、8、9、10、11、12、17 课。
- **开发环境**：当前 Orb 已启用 Go LSP，待推送后在新 Orb 验证。
- **下一步**：
  1. 在本机 Docker（OrbStack）补跑 `just test-linux-fs`（ext4 / xfs 冒烟）与 10 分钟完整 `just stress-m1`（云端 Orb 无 Docker daemon，已实跑原生 Linux `just ci`、20 秒 WAL 模糊测试与 30 秒 `-race` 模型对拍）；
  2. 作者按讲解稿阅读 M1 核心代码；随后进入 M2（前置课第 6、13、14 课）。
- **阻塞**：无。

## 2. 里程碑看板

状态记号：`—` 未开始 · `◐` 进行中（「计划」列中表示已写出、待确认） · `✓` 完成 · `跳过` 作者选择跳过。

- 「课」一列对应 `AGENTS.md` 第 4 节的课程对照表；「讲解」一列在简述档模块中表示简述。
- 「提交」一列填模块完成时的提交号。

### M0 · 骨架与契约

| 模块 | 课 | 计划 | 实现 | 自审 | 讲解 | 提交 |
|---|---|---|---|---|---|---|
| go.mod、目录、LICENSE、justfile、CI | — | ✓ | ✓ | ✓ | ✓ | `d166dd2` |
| Amp Files 的 Go LSP | — | — | ✓ | ✓ | ✓ | — |
| 错误类型（10 个，SC-20） | — | ✓ | ✓ | ✓ | ✓ | `332cec5` |
| `vfs` 接口 + os 实现 | 第 2 课 ✓ | ✓ | ✓ | ✓ | ✓ | `7160492` |
| 内存 vfs（区分已同步 / 未同步、记录操作轨迹） | 第 2 课 ✓ | ✓ | ✓ | ✓ | ✓ | `7160492` |
| Options（两层）、Comparer | — | ✓ | ✓ | ✓ | ✓ | `db7a167` |
| Amp Orbs 工具配置 | — | ✓ | ✓ | 本机通过，云端待验 | ✓ | `ef20c54` |
| Amp 官方开发流程 | — | ✓ | ✓ | 本机通过，云端待验 | ✓ | 待提交 |

### M1 · WAL 与崩溃恢复（过渡实现，DU §13）

| 模块 | 课 | 计划 | 实现 | 自审 | 讲解 | 提交 |
|---|---|---|---|---|---|---|
| 内部键与 InternalCompare | 第 11 课 跳过 | ✓ | ✓ | ✓ | ✓ | `c8e0d86` |
| WAL 编解码与残尾判定 | 第 4、7、8 课 跳过 | ✓ | ✓ | ✓ | ✓ | `a3362b4` |
| 跳表内存表 | 第 10 课 跳过 | ✓ | ✓ | ✓ | ✓ | `858468c` |
| 组提交管线与停写 | 第 9 课 跳过 | ✓ | ✓ | ✓ | ✓ | `264a171` |
| 毒化 | 第 3 课 ◐ | ✓ | ✓ | ✓ | ✓ | `264a171` |
| 恢复（T1–T6，含 SC-64） | 第 12 课 跳过 | ✓ | ✓ | ✓ | ✓ | `264a171` |
| 崩溃检查器（WAL 部分）、模型对拍、故障注入 | 第 17 课 跳过 | ✓ | ✓ | ✓ | ✓ | `aa87a2c` + 本次收口 |
| `cairnkv-cli dump`（WAL）与台账守卫 | — | ✓ | ✓ | ✓ | ✓ | 本次收口 |

### M2–M5（开工前再细化）

| 里程碑 | 状态 | 备注 |
|---|---|---|
| M2 文件格式、读路径、完整 Open 协议 | — | 课：6、13、14 |
| M3 合并与度量 | — | 课：15、16 |
| M4 网络与工具 | — | |
| M5 示例与实验 | — | `examples/fraud` 方案已定稿（`docs/plans/m5-fraud-demo.md`，SC-63）；依赖 H-4、H-5 |

## 3. 悬而未决

| # | 事项 | 何时需要 |
|---|---|---|
| H-4 | ✓ 已决定（2026-11-01）：公开仓库 https://github.com/LystranG/cairnkv 。之后可用 Actions 的 Ubuntu runner 跑 dm-log-writes 实验；先验证 runner 内核是否带这个模块 | M5 之前做验证 |
| H-5 | M5 的最终性能数据在哪里测 | M5 之前 |
| FF §9.2 | 6 个 hex 样例待补（9.2.1 跨块 WAL 已在 M1 补齐；余下 MANIFEST、数据块、索引、过滤器、最小 SSTable、压缩阈值） | M2 实现时 |
| U-7 / U-8 / U-13 | 参数最优性等未核验项 | M3 参数扫描 |

## 4. 会话日志（保留最近约 10 条，更早的移到 `docs/progress-log.md`）

| 日期 | 做了什么 | 提交 |
|---|---|---|
| 2026-10-29 | 研究文档入库；规格收口决议 SC-01 ~ SC-42；写出 file-format.md、durability.md；草案 v0.2 | `c75ce85` |
| 2026-10-29 | 三路对抗式审阅（11 个 P0、28 个 P1），修订为 SC-43 ~ SC-58；FF / DU 第二版；独立脚本算出测试向量 | `8c359d8` |
| 2026-10-31 | 协作方式定为「AI 写全部代码、作者读代码学原理、每个模块开工前先上课」；新增 CLAUDE.md；learning/ 入库，MISSION 更新 | `1c4bd27` |
| 2026-10-31 | 进度改用仓库内文件跟踪（不用 GitHub Issue），新增本文件 | `14b0735` |
| 2026-11-01 | 创建公开仓库 LystranG/cairnkv 并推送 main | `ea9e3ed` |
| 2026-11-06 | 发布第 2 课（fsync 刷到哪：设备写缓存、F_FULLFSYNC、fdatasync、O_DIRECT）；新增 classify.js 组件；速查表补第 2 课；收第 1 课作业，更正第 1 课与速查表中过时的标记切换顺序（SC-47）；第 2 课完成 | `c58b9f9` |
| 2026-11-06 | 写出 M0 计划 `docs/plans/m0.md`；spec-closure 新增 §2.5（SC-59 共享基础包、SC-60 vfs 细化、SC-61 Options 逐步加字段、SC-62 依赖检查）；草案 §6.1 目录树补 `internal/base`、`test/arch`、`docs/plans` | `d166dd2` |
| 2026-11-06 | 实现 M0：go.mod、LICENSE、justfile、CI、`test/arch` 依赖检查；`internal/base` 错误与 Comparer；`vfs` 接口、os 实现、内存实现（持久化模型、轨迹、CrashClone）；Options。两路自审后修复 6 处；`just ci`、`just test-linux` 通过 | `d166dd2` … `db7a167` |
| 2026-11-06 | CLAUDE.md 新增写作规则：中文注释遵从 `/humanizer-zh`，commit 信息用英文并遵从 `/humanizer` | `0e03707` |
| 2026-12-20 | 新增 BB worktree setup 配置（`.bb-env-setup.sh`、`.worktreeinclude`）与 `.graphifyignore`，将 `graphify-out/` 加入 `.gitignore`，完成 `/graphify` 初始化 | `7bee408` |
| 2026-12-24 | 配置 Amp Orbs 的 CodeGraph、Graphify 和激活同步；项目 Pre-setup 已回读核对，待新 Orb 验证 | `ef20c54` |
| 2026-12-24 | 改用 Amp 官方开发流程，Matt Pocock 技能仅保留在本地；已核对个人指令及中英文 Humanizer 来源 | `83f9e4a` |
| 2026-12-25 | 定稿 M5 实时支付风控状态引擎演示方案（`docs/plans/m5-fraud-demo.md`），新增决议 SC-63 替换 `examples/timeseries`；`.agents/setup` 补齐 `just` 与 Go 1.27.5 安装，`just ci` 在云端 Orb 通过 | `1100af4`、`607c384` |
| 2026-12-25 | 完成 M1 全量设计与实现：修订 DU §13 T4 并记录 SC-64/SC-65；补齐 FF §9.2.1 独立跨块 WAL 向量；实现 `internal/keys`、`internal/wal`、`internal/memtable`、`internal/metrics`、`internal/errorfs`、`internal/engine`、根包公开 API、`vfs` 第 2/3/4 类崩溃模式与钩子、`cmd/cairnkv-cli dump`、`test/model` 有序对拍、`test/crash` I-4 深度 2 嵌套崩溃检查器（3,439 状态）与 `SIGKILL` 验收、`test/arch` 55 编号台账守卫；新增 `test-linux-fs` 与 `stress-m1` recipe；`just ci`、20s WAL fuzz、30s `-race` 对拍通过 | `cc46963` … HEAD |
| 2026-12-27 | 开始补 M1 第 3 课：fsync 失败与毒化，待核对作业 | — |
| 2026-12-31 | 配置 gopls，验证重复唤醒、悬停信息、跨文件定义与引用查询 | — |
