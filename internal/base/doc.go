// Package base 存放各层共享、零依赖的基础类型：公开哨兵错误与用户键比较器 Comparer。
//
// 为什么单独成包（SC-59）：根包 cairnkv 会引用 internal/engine，而 internal/wal、
// internal/sstable 等包又要返回 ErrCorruption、使用 Comparer。如果把它们定义在根包，
// 就会形成导入环。所以定义放在这里，根包用变量和类型别名重新导出。
//
// 不变量：本包只引用标准库，不引用本模块的任何其他包（test/arch 的层级表中层号为 0）。
package base
