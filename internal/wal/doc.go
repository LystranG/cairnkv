// Package wal 实现 CairnKV 的预写日志编解码、写入器与残尾判定（FF §2、DU §5.3、§8.3）。
//
// 职责：
//   - 48 字节文件头（魔数 CairnWAL、版本号、blockSize、fileNum、dbID、自校验和）；
//   - 32 KiB 物理块 + 19 字节带上下文校验和与 syncOffset 的 chunk（I-1）；
//   - 批次逻辑记录的编码、严格最短 varint 解析与序号防回绕校验；
//   - 写入器维护 flushedOffset / syncedOffset，Sync 先写出未满块再 fsync（INV-1）；
//   - 读取器区分「非最后 WAL 严检」与「最后 WAL 逐字节作证扫描」（DU §8.3）。
//
// 不变量：
//   - 位于依赖层级第 2 层，只依赖 internal/base、internal/keys、vfs 与标准库；
//   - 写入完一个 chunk 后，若块内剩余空间 < 20 字节，必须立即写零填满块尾；
//   - 校验和正确但违反结构约束的 chunk，不论位于文件何处一律报 ErrCorruption。
package wal
