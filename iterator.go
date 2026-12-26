package cairnkv

import "github.com/LystranG/cairnkv/internal/engine"

// Iterator 是用户级有序范围扫描接口（F-05、F-06）。
// Key() 与 Value() 返回的切片仅在下一次移动或 Close 之前有效；用完必须调用 Close()。
type Iterator = engine.Iterator

// IterOptions 控制范围扫描的半开区间 [LowerBound, UpperBound) 与快照视图。
type IterOptions struct {
	LowerBound []byte
	UpperBound []byte
	Snapshot   *Snapshot
}
