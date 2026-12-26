// Package memtable 实现 CairnKV 的单写者 arena 跳表内存表（D02 §3、DU §2.5、§5.1）。
//
// 职责：
//   - 在 Go 堆内连续字节数组 arena 上存放跳表节点，以 32 位偏移链接（偏移 0 保留为 nil），
//     减少小对象分配与 GC 扫描；
//   - 保证每个条目的实际 arena 占用不超过 len(userKey) + len(value) + EntryOverhead (128B)（SC-53），
//     并在 Prepare 阶段先于 WAL 写入预留空间（INV-3）；
//   - 对外收窄为写入、点查、内部键迭代与内存会计，不暴露跳表塔高或单写者内部结构；
//   - 维护五状态机（active → immutable → flushing → flushed → freed）与 writerRefs / readerRefs 双引用计数（INV-2）。
//
// 不变量：
//   - 位于依赖层级第 2 层，只依赖 internal/base、internal/keys 与标准库；
//   - 单写者由提交管线串行化；多读者无需持锁，通过原子读取 next 偏移与不可变 arena 字节实现并发安全。
package memtable
