// Package cairnkv 是一个嵌入式 LSM-Tree 键值引擎的公开入口，也是本模块唯一的稳定级 API。
//
// 职责：对外暴露 Open、DB 接口、Options 与公开错误；具体实现都在 internal/ 下，
// 由本包装配（docs/cairnkv-design-overview-go.md §6）。
//
// 规格的权威来源：
//   - 字节布局：docs/file-format.md
//   - 确认语义、协议与恢复：docs/durability.md
//   - 各项决定及其理由：docs/spec-closure.md
//
// 当前处于 M0（骨架与契约）：只有错误、Comparer 与 Options，Open 在 M1 加入。
package cairnkv
