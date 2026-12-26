// Package crash 实现测试金字塔 L2：前缀一致性崩溃检查器（I-4，DU §11）、vfs 故障注入与强杀进程验收。
//
// 职责：
//   - 在不超过约 200 次 vfs 操作的工作负载上，穷举每个崩溃点（含 Open 自身操作，嵌套深度 2）的五类崩溃状态；
//   - 对每个崩溃状态断言 PC-1（前缀一致性）、PC-2（非毒化失败批次绝不出现）、PC-3（Open 必成功）、
//     PC-4（进程崩溃保留全部已确认写入含 NoSync）；
//   - 用独立子进程 SIGKILL 验证草案验收标准 1（SyncAlways 与 SyncGroupCommit）。
package crash
