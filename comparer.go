package cairnkv

import "github.com/LystranG/cairnkv/internal/base"

// Comparer 定义用户键的全序：Compare、Name、Separator、Successor 四个方法（SC-10）。
// 契约与默认实现的算法见 internal/base/comparer.go。
//
// 它是 internal/base.Comparer 的类型别名（SC-59）：引擎内部各层与公开 API 用的是同一个类型。
type Comparer = base.Comparer

// DefaultComparer 是字节序比较器（与 bytes.Compare 一致），名字为 "cairnkv.BytewiseComparator"。
// Options.Comparer 为 nil 时使用它。
var DefaultComparer = base.DefaultComparer
