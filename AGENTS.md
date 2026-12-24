# CairnKV 项目协作指引

CairnKV 是用 Go 实现的嵌入式 LSM-Tree 键值引擎，模块路径为 `github.com/LystranG/cairnkv`。作者的目标是**通过开发来学习存储引擎原理**：全部代码由 AI 编写，作者通过读代码和讲解来理解原理。代码要写得易读、讲得清楚，这与写对同样重要。

## 0. 会话开始与结束

- **开始**：先读 `docs/progress.md`，弄清当前所在的里程碑和模块、下一步、阻塞项，再动手。如果作者的请求与进度文件冲突（例如跳过某一步），按作者说的做，并把调整记进进度文件。
- **结束**：交付一个模块、做完一步，或会话结束之前，按下面三条更新 `docs/progress.md`，**并和代码放进同一次提交**：
  - 「当前位置」：写清下一步要做什么；
  - 看板：更新对应模块的各列状态；
  - 会话日志：追加一行。
- 进度文件只记「做到哪了、下一步做什么」。其他内容各有固定位置：设计决策写进 `docs/spec-closure.md`，学习状态写进 `learning/`，不要在进度文件里重复。

## 1. 文档权威顺序

1. `docs/file-format.md`：字节布局、解析判定、错误分类
2. `docs/durability.md`：确认语义、协议步骤、恢复、毒化与关闭
3. `docs/spec-closure.md`：各项决定及其理由（SC-xx、I-x）
4. `docs/cairnkv-design-overview-go.md`：需求（草案 v0.2）
5. `docs/research/`：研究记录，**只读、不修改**
6. `docs/learning-path.md`、`docs/cairnkv-reference-and-innovation.md`、`learning/`：学习材料，可能含过时信息

代码与规格不一致时，以规格为准。如果是规格本身有误，**先改规格（附上理由）再改代码**，并在 spec-closure 里记一条。实现计划的参考是 `docs/research/DELIVERABLE-03-implementation-plan.md`，但其中凡被 spec-closure §5 列为已取代的条目，一律以新规格为准。

## 2. 分工：AI 写全部代码，按讲解深度分两档

| 档位 | 范围 | 交付时附什么 |
|---|---|---|
| **精讲** | 体现原理的核心模块：内部键与 `InternalCompare`、WAL 编解码与残尾判定、恢复流程（重放、`allocSeq`、Open 步骤）、跳表内存表、组提交管线、毒化、SSTable（块、索引、过滤器、footer）、MANIFEST 与标记文件、合并与版本丢弃、停写背压、内存 vfs 与崩溃检查器 | 一份「讲解稿」（§3）。建议的阅读入口：先读哪个文件、哪个函数 |
| **简述** | 工程性代码：justfile、CI、os 版 vfs、Options 默认值与校验、错误类型定义、故障注入框架、模型对拍框架、块缓存、命令行工具、网络层、基准测试、文档与自检脚本 | 几句话说明接口和用法 |

- 作者可以随时调整，比如「这块讲细一点」或者「这块不用讲了」。
- 遇到不在表中的模块，按是否体现存储原理归档，并在开始前告知作者。

## 3. 讲解稿（精讲档的交付要求）

每个精讲模块交付时附上讲解稿，篇幅 15–30 行：

- **原理**：这块代码解决什么问题，换一种做法会出什么错
- **阅读路线**：按顺序列出 3–5 个关键函数（`文件:行号`），每个用一句话说明它做什么
- **规格对照**：落实了哪些 FF / DU 条目
- **易错点**：最容易写错的 2–3 处，以及哪个测试覆盖了它们
- **偏离**：与 LevelDB / Pebble 有意不同的地方
- **自测问题**：2–3 个，例如「如果去掉 L3 的重查，会出现什么竞态？」作者可以回答，也可以跳过

代码本身也要服务于阅读：关键分支旁边用注释写清楚「为什么」，而不仅是「做了什么」。

## 4. 每个模块的工作循环

0. **先学理论**：开工前提醒作者上对应的课。按 `learning/MISSION.md` 和 `learning/NOTES.md` 安排课程，用 Amp 的代码讲解和 Artifacts 制作教材，将课程和学习记录分别保存到 `learning/lessons/` 和 `learning/learning-records/`。模块与课程的对应见下表。没有对应课程的模块（简述档）跳过这一步。作者可以说「先跳过」，那就直接进入第 1 步，并在交付时提示这块还欠一课。
1. **计划**：开工前给出该模块的文件清单、接口草案和测试清单，等作者确认。
2. **测试先行**：先把 FF §9 的样例和 DU 中的不变量写成测试，确认测试能暴露缺失的行为。样例必须由独立脚本或手算得出，**不能用被测编码器生成**。
3. **实现**：按规格编写，运行 `just ci` 通过。
4. **审查**：模块完成后对照规格和项目规范自审，审出的问题修完再交付。
5. **交付**：附上讲解稿或简述。作者读代码时提出的问题，答完之后回改代码注释，让下一位读者不必再问。
6. **复盘**：实测推翻了规格的，按第 1 节回改；作者想记学习笔记时，记在 `learning/` 下。

**模块与课程的对应**（课程编号见 `learning/NOTES.md` 的「课程路线」，以那里为准；路线调整时同步更新本表）：

| 里程碑 / 模块 | 开工前的课 |
|---|---|
| M0 vfs（目录同步、内存 vfs 的同步状态建模） | 1 持久化链路与原子替换（已完成 0001）、2 `F_FULLFSYNC` / `fdatasync` |
| M1 毒化 | 3 fsync 失败语义 |
| M1 WAL 编解码与残尾判定 | 4 torn write 与 CRC、7 LSM 全景、8 WAL 记录格式 |
| M1 组提交 | 9 组提交与确认点 |
| M1 内存表 | 10 skiplist / arena |
| M1 内部键 | 11 internal key 与 InternalCompare |
| M1 恢复 | 12 恢复与序号重建 |
| M1 崩溃检查器、模型对拍 | 17 故障注入与模型对拍 |
| M2 SSTable 块 / 过滤器 | 13 前缀压缩与 restart points、14 Bloom 过滤器 |
| M2 MANIFEST 与标记文件 | 6 文件系统差异（Pillai） |
| M3 合并 / 墓碑 | 15 leveled vs tiered 与 RUM、16 墓碑与回收条件 |

课程编写时注意：
- `learning/` 里的旧材料可能过时，例如 `logSeqNum` 等说法。讲到规格细节时，以 `docs/file-format.md` 和 `docs/durability.md` 为准。
- 课后的练习尽量落到本仓库刚写好或即将写的代码上。

## 5. 代码约定

- 每个包都要有包注释，写明职责和不变量。函数、方法、变量要有说明注释。
- 持久化相关的代码用 `// durability: define <编号>` 标注**唯一**的主落点，其他相关位置用 `// durability: see <编号>`（spec-closure I-5(b)）。
- 遵守 `testing/synctest` 的约束（spec-closure I-6）：长时间等待用 channel 或 `sync.Cond`；后台协程只能由 `Open` 启动、由 `Close` 回收；不使用全局可变状态。
- 依赖方向（草案 §6.2）：`internal/*` 不得引用 `server`、`client`、`proto`、`cmd`；`vfs` 不得引用 `internal/*`。
- 不引入非必要的依赖。目前已批准的只有 `github.com/klauspost/compress`。
- 测试中落盘的数据放在临时目录或 Docker 容器卷中，**不要放在 macOS 目录的绑定挂载上**。
- 中文注释遵从 `/humanizer-zh` 的约束。写完或改完注释后按它检查一遍：去掉铺垫、拔高和套话，不替代码编造它没有做到的保证，保留「为什么」、限定条件和规格编号。

## 6. 命令与验证

- 先运行 `just --list`。门禁命令是 `just ci`，Linux 下的测试是 `just test-linux`（M0 起提供），文件系统冒烟测试是 `just test-linux-fs`（M1 起提供）。
- 不要宣称自己没有实际运行过的检查已经通过。
- 写代码之前，需要作者明确授权开始该里程碑或模块；先给出计划，等作者确认。
- 提交与推送遵循全局规则：提交前确认，推送前征得同意。仓库已公开在 https://github.com/LystranG/cairnkv ，推送前仍须作者同意。
- commit 信息用英文，沿用 Conventional Commits 前缀（`feat:`、`docs:` 等），并遵从 `/humanizer`（英文版）的约束：不用 em dash，不写「not X but Y」式对比和收尾空话，不夸大改动的作用，只写这次提交实际做了什么。

## Amp Code

- 开发时使用 Amp 官方的规划、验证和审查能力（`planning-work`、`proving-changes`、`reviewing-code`），按第 4 节执行各环节。即使本机还能发现 Matt Pocock 的技能，也优先使用官方流程。
- 项目技能放在 `.agents/skills/`。首次连接时核对 `.amp/settings.json`，在 Orb 对话框中批准两个服务。本机 CLI 用 `amp mcp doctor` 检查连接。
- 先用 Graphify 查架构与规格，再用 `codegraph_explore` 查 Go 符号、引用和调用链。Amp Orbs 通过 `.agents/setup` 安装工具、建立索引和配置 Git hooks，激活或唤醒时通过 `.agents/resume` 同步索引。
- 本机 Git hooks 在提交、切换分支、合并和改写历史后按需更新代码图谱。新克隆可运行 `graphify hook install` 安装官方 hooks。文档语义变更用 `/graphify --update` 更新。

## graphify

This project has a knowledge graph at graphify-out/ with god nodes, community structure, and cross-file relationships.

When the user types `/graphify`, use the installed graphify skill or instructions before doing anything else.

Rules:
- When graphify-out/graph.json exists, use the graph before your first grep, search or source-file read for a codebase question, and put this rule in every subagent prompt that explores code. For a precise structural lookup, run a terse `file:line` command — `graphify def NAME`, `graphify callers NAME` / `graphify callees NAME` (add `--depth 3` for callers of callers), `graphify chain FROM TO`, `graphify importers FILE`, `graphify tests NAME`, or `graphify outline FILE`; `callers` already cross-checks with rg, so do not grep again to confirm. Use `graphify query "<question>"` for a broad question about how a feature spans files. Read raw files only for the lines these commands point to. Use `graphify path "<A>" "<B>"` for relationships and `graphify explain "<concept>"` for focused concepts. When the answer is under a Markdown heading, `graphify section "<heading>"` prints that section's text, so the .md need not be opened. These return a scoped subgraph, usually much smaller than GRAPH_REPORT.md or raw grep output.
- Dirty graphify-out/ files are expected after hooks or incremental updates; dirty graph files are not a reason to skip graphify. Only skip graphify if the task is about stale or incorrect graph output, or the user explicitly says not to use it.
- If graphify-out/wiki/index.md exists, use it for broad navigation instead of raw source browsing.
- Read graphify-out/GRAPH_REPORT.md only for broad architecture review or when query/path/explain do not surface enough context.
- After modifying code, run `graphify update .` to keep the graph current (AST-only, no API cost).
- A committed graphify-out/graph.json is rewritten whole on every build, so a large diff to it in a pull request is expected. Do not flag it as churn or suggest skipping the graph rebuild or its hooks.
