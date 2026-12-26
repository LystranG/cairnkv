// Package keys 定义 CairnKV 的内部键格式、序号范围与全序比较规则（docs/file-format.md §1）。
//
// 职责：
//   - 编码与解析内部键 user_key ‖ trailer（小端 uint64，值为 (seq << 8) | kind）；
//   - 区分两类合法内部键：数据键（seq ∈ [10, 2^56−2] 且 kind ∈ {Set, Delete}）
//     与查找键（seq = SeqMax 且 kind = KindSeek）；
//   - 实现 InternalCompare：用户键按 Comparer.Compare 升序，同键按 trailer 数值降序。
//
// 不变量：
//   - 本包在依赖层级中位于第 1 层，只依赖 internal/base 与标准库（test/arch 检查）；
//   - trailer 降序是格式常量：对 8 字节小端表示直接做字节序比较会返回最旧版本，必须解码为 uint64 后再比。
package keys
