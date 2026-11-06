package base

import "bytes"

// Comparer 定义用户键的全序（SC-10）。实现必须是纯函数，可以被并发调用，并且不得修改传入的切片。
//
// 引擎在内部键（用户键 ‖ 序号与类型）上比较时，先用 Compare 比较用户键（FF §1）。
type Comparer interface {
	// Compare 返回负数、0、正数，分别表示 a < b、a = b、a > b，约定与 bytes.Compare 相同。
	Compare(a, b []byte) int

	// Name 是比较器的名字，写入 MANIFEST 与 SSTable 属性块。
	// 重开库时与 Options.Comparer.Name() 不一致 ⇒ ErrInvalidOptions（DU R5）。
	// 改变排序的实现必须换一个名字，否则已有文件会被按错误的顺序读取。
	Name() string

	// Separator 要求 a < b，返回 x 满足 a ≤ x < b，用作相邻两个数据块之间的索引分隔键。
	// x 越短，索引块越小；返回 a 本身永远是正确的。
	// 写入端会再检查一遍契约，不满足就退回用 a（FF §5.5），所以实现写错也不会产生错误的索引。
	// 返回值可能与 a 共享底层数组，调用者不得修改它。
	Separator(a, b []byte) []byte

	// Successor 返回 x 满足 x ≥ a，用作最后一个数据块的索引分隔键。返回 a 本身永远是正确的。
	// 返回值可能与 a 共享底层数组，调用者不得修改它。
	Successor(a []byte) []byte
}

// DefaultComparer 是字节序比较器，名字为 "cairnkv.BytewiseComparator"。
//
// 不沿用 LevelDB 的 "leveldb.BytewiseComparator"：CairnKV 的文件格式与 LevelDB 不兼容，
// 用自己的名字可以避免两者被误认为可以互读。
//
// 它是包级变量（与 Pebble 的 base.DefaultComparer 相同），但只读：任何代码都不得给它赋值。
// bytewiseComparer 没有字段，所以它本身不携带可变状态。
var DefaultComparer Comparer = bytewiseComparer{}

// bytewiseComparer 按无符号字节的字典序比较。
// Separator 与 Successor 采用 LevelDB 的 FindShortestSeparator / FindShortSuccessor
// （leveldb/util/comparator.cc）：只求正确且足够短，不追求最短。
type bytewiseComparer struct{}

// Compare 见 Comparer.Compare。
func (bytewiseComparer) Compare(a, b []byte) int { return bytes.Compare(a, b) }

// Name 见 Comparer.Name。
func (bytewiseComparer) Name() string { return "cairnkv.BytewiseComparator" }

// Separator 见 Comparer.Separator。
//
// 做法：找到 a、b 第一个不同的字节位置 i。如果 a[i] + 1 < b[i]，就返回 a[:i] ‖ (a[i] + 1)。
// 例如 a = "abc1xyz"、b = "abc3" 得到 "abc2"：它大于 a（第 i 位更大），小于 b（第 i 位更小）。
// 其余情况都返回 a：
//   - 一个是另一个的前缀：截断后的结果会等于前缀本身，未必落在 [a, b) 里；
//   - a[i] + 1 == b[i]：加一之后等于 b 的前缀，可能不小于 b（例如 a = "ab"、b = "ac"）；
//   - a[i] == 0xff：加一会溢出（实际上 a[i] < b[i] 时不会出现，这里一并防住）。
func (bytewiseComparer) Separator(a, b []byte) []byte {
	n := min(len(a), len(b))
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	if i >= n {
		return a
	}
	if c := a[i]; c < 0xff && c+1 < b[i] {
		return incrementAt(a, i)
	}
	return a
}

// Successor 见 Comparer.Successor。
//
// 做法：找到第一个不是 0xff 的字节 a[i]，返回 a[:i] ‖ (a[i] + 1)，例如 "abc" 得到 "b"。
// 结果大于 a，因为第 i 位更大、更早的字节相同。全是 0xff（或为空）时没有更短的后继，返回 a。
func (bytewiseComparer) Successor(a []byte) []byte {
	for i, c := range a {
		if c != 0xff {
			return incrementAt(a, i)
		}
	}
	return a
}

// incrementAt 返回 a[:i] ‖ (a[i] + 1)，新分配，不修改调用者的 a。调用者保证 a[i] < 0xff。
func incrementAt(a []byte, i int) []byte {
	x := append([]byte(nil), a[:i+1]...)
	x[i]++
	return x
}
