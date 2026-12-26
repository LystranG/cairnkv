// Package metrics 定义 CairnKV 运行期指标结构（SC-65、DU §3.3、§8.3）。
//
// 职责：
//   - 提供跨引擎与根包共享的只读指标快照类型，按里程碑逐步增补字段（SC-61）；
//   - M1 包含 WALTornTailBytes、WriteStallCount、WriteStallNanos。
//
// 不变量：
//   - 位于依赖层级第 2 层，零外部依赖（test/arch 检查）。
package metrics
