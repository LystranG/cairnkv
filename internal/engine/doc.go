// Package engine 装配 CairnKV 的核心存储引擎：毒化状态机、组提交管线、读写路径、快照与恢复。
//
// 职责（M1 范围，DU §13）：
//   - 落实组提交 L1–L11、三档同步 AP-1..3、不变量 INV-1..9 与 WAL 轮换 W1–W4；
//   - 落实毒化状态机 PS-1/PS-2/PS-5 与效果 E1–E6、关闭协议 C1–C6；
//   - 落实 M1 过渡恢复协议 T1–T6（含 SC-64 对 X==0 残头 WAL 的处理）与父目录同步 D0 / D5 / D6；
//   - 提供多内存表归并迭代（含 AS-1 严格全序断言）与快照隔离。
//
// 不变量：
//   - 位于依赖层级第 6 层，不引用 server、client、proto、cmd（test/arch 检查）；
//   - 遵守 testing/synctest 约束（I-6）：长等待均走 channel，无全局可变状态，所有后台资源由 Open/Close 管理。
package engine
