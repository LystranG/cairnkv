// Package errorfs 提供基于公开 vfs.FS 的故障注入包装（D03 M1-12，SC-04）。
//
// 职责：
//   - 在不修改引擎代码的前提下，对任意 vfs.FS / vfs.File 调用按谓词和策略注入错误；
//   - 用于验证毒化触发条件（PS-1 / PS-2）、Open 失败资源清理（DU §8.5）与故障恢复。
//
// 不变量：
//   - 本包位于依赖层级第 1 层，只依赖 vfs 与标准库（test/arch 检查）；
//   - 不包含已取消的 OpFileFlush（SC-04），完整覆盖 OpenReadWrite 与 OpenDir（SC-60）。
package errorfs
