package cairnkv

import "github.com/LystranG/cairnkv/internal/engine"

// Batch 是一组将通过 DB.Apply 原子提交的变更操作（F-07）。
type Batch struct {
	inner *engine.Batch
}

// NewBatch 创建一个独立的空写批次。
func NewBatch() *Batch {
	return &Batch{inner: engine.NewBatch()}
}

// Set 向批次追加一次键值写入。
func (b *Batch) Set(key, value []byte) {
	b.inner.Set(key, value)
}

// Delete 向批次追加一次删除墓碑。
func (b *Batch) Delete(key []byte) {
	b.inner.Delete(key)
}

// Count 返回批次内的操作总数。
func (b *Batch) Count() int {
	return b.inner.Count()
}

// Reset 清空批次内容以便复用。
func (b *Batch) Reset() {
	b.inner.Reset()
}
