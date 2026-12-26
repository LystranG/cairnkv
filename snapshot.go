package cairnkv

import "github.com/LystranG/cairnkv/internal/engine"

// Snapshot 是只读时间点视图，固定创建时刻的可见数据，不受后续写入影响（F-08、SC-31）。
type Snapshot struct {
	inner *engine.Snapshot
}

// Get 在快照时间点点查 key；不存在时返回 ErrNotFound。
func (s *Snapshot) Get(key []byte) ([]byte, error) {
	return s.inner.Get(key)
}

// NewIter 返回绑定到本快照的范围迭代器；opts 中的 Snapshot 字段会被忽略。
func (s *Snapshot) NewIter(opts *IterOptions) (Iterator, error) {
	if opts == nil {
		return s.inner.NewIter(nil)
	}
	return s.inner.NewIter(&engine.IterOptions{
		LowerBound: opts.LowerBound,
		UpperBound: opts.UpperBound,
	})
}

// Close 释放快照持有的底层引用（SC-31）。未关闭的快照会阻止后续版本回收。
func (s *Snapshot) Close() error {
	return s.inner.Close()
}
