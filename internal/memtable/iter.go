package memtable

// Iterator 按内部键全序（InternalCompare）遍历单张 MemTable。
// 迭代器持有一次 readerRef，用完必须调用 Close。
type Iterator struct {
	m      *MemTable
	cur    uint32 // 当前节点偏移，0 表示无效位置
	closed bool
}

// First 定位到第一条记录。
func (it *Iterator) First() bool {
	if it.closed {
		return false
	}
	it.cur = it.m.skl.arena.getNext(it.m.skl.head, 0)
	return it.cur != 0
}

// Last 定位到最后一条记录。
func (it *Iterator) Last() bool {
	if it.closed {
		return false
	}
	it.cur = it.m.skl.findLast()
	return it.cur != 0
}

// SeekGE 定位到第一个内部键 ≥ target 的记录。
func (it *Iterator) SeekGE(target []byte) bool {
	if it.closed {
		return false
	}
	it.cur = it.m.skl.findGE(target)
	return it.cur != 0
}

// SeekLT 定位到最后一个内部键严格 < target 的记录。
func (it *Iterator) SeekLT(target []byte) bool {
	if it.closed {
		return false
	}
	it.cur = it.m.skl.findLT(target)
	return it.cur != 0
}

// Next 前进一条记录。
func (it *Iterator) Next() bool {
	if it.closed || it.cur == 0 {
		return false
	}
	it.cur = it.m.skl.arena.getNext(it.cur, 0)
	return it.cur != 0
}

// Prev 后退一条记录（按当前键重新查找严格小于它的最大键，无需反向指针）。
func (it *Iterator) Prev() bool {
	if it.closed || it.cur == 0 {
		return false
	}
	it.cur = it.m.skl.findLT(it.m.skl.arena.nodeKey(it.cur))
	return it.cur != 0
}

// Valid 报告迭代器是否停在有效记录上。
func (it *Iterator) Valid() bool {
	return !it.closed && it.cur != 0
}

// InternalKey 返回当前条目的完整内部键（user_key ‖ trailer），调用方不得修改。
func (it *Iterator) InternalKey() []byte {
	if !it.Valid() {
		return nil
	}
	return it.m.skl.arena.nodeKey(it.cur)
}

// Value 返回当前条目的值切片，调用方不得修改。
func (it *Iterator) Value() []byte {
	if !it.Valid() {
		return nil
	}
	return it.m.skl.arena.nodeValue(it.cur)
}

// Close 释放读引用，可重复调用。
func (it *Iterator) Close() error {
	if !it.closed {
		it.closed = true
		it.cur = 0
		it.m.UnrefReader()
	}
	return nil
}
