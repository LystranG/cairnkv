package memtable

import (
	"encoding/binary"
	"math"
	"sync/atomic"
	"unsafe"
)

const (
	// EntryOverhead 是每个条目在内存表占用估算中的固定开销上界（SC-53、DU §2.5）。
	// 单条节点最大占用 = 3B 对齐 + 12B 节点头 + 80B(20×4B 塔) + 8B trailer = 103B ≤ 128B。
	EntryOverhead = 128

	// maxHeight 与 pValue 采用 Pebble/Pugh 约定（D02 §3.1，口径限定见该节）。
	maxHeight     = 20
	nodeAlignment = 4

	// 节点固定头：keyLen(4B) + valLen(4B) + height(4B) = 12B。
	nodeHeaderSize = 12
	// headReserve 为保留偏移 0（4B）与哨兵头节点预留的额外空间，不计入用户可见容量。
	headReserve = 128
)

// arena 是一块预分配好的 4 字节对齐内存区，写后不可变，支持单写者追加与多读者无锁读取。
type arena struct {
	words []uint32 // 保持底层切片引用，确保 4 字节对齐
	buf   []byte   // 指向 words 同一块内存
	used  atomic.Uint32
}

// newArena 分配总容量为 capacity + headReserve 的 arena，偏移 0..4 保留作为 nil。
func newArena(capacity int) *arena {
	total := uint64(capacity) + headReserve
	if total > math.MaxUint32-nodeAlignment {
		panic("memtable: arena size exceeds uint32 offset space")
	}
	wordCount := (total + 3) / 4
	words := make([]uint32, wordCount)
	buf := unsafe.Slice((*byte)(unsafe.Pointer(&words[0])), len(words)*4)
	a := &arena{words: words, buf: buf}
	// 偏移 0 保留为 nil 节点；从 4 开始分配。
	a.used.Store(nodeAlignment)
	return a
}

// allocNode 在 arena 中分配一个实际高度为 height 的跳表节点，并返回 4 字节对齐的起始偏移。
// 节点布局：[keyLen:4][valLen:4][height:4][next[0..height-1]:4*height][key:keyLen][val:valLen]
func (a *arena) allocNode(height int, keyLen, valLen int) (off uint32, consumed int) {
	start := a.used.Load()
	aligned := (start + nodeAlignment - 1) &^ (nodeAlignment - 1)
	size := uint32(nodeHeaderSize + height*4 + keyLen + valLen)
	end := aligned + size
	if int(end) > len(a.buf) {
		panic("memtable: arena overflow (INV-3 reservation invariant violated)")
	}
	a.used.Store(end)
	binary.LittleEndian.PutUint32(a.buf[aligned:aligned+4], uint32(keyLen))
	binary.LittleEndian.PutUint32(a.buf[aligned+4:aligned+8], uint32(valLen))
	binary.LittleEndian.PutUint32(a.buf[aligned+8:aligned+12], uint32(height))
	return aligned, int(end - start)
}

func (a *arena) nodeKey(off uint32) []byte {
	keyLen := binary.LittleEndian.Uint32(a.buf[off : off+4])
	height := binary.LittleEndian.Uint32(a.buf[off+8 : off+12])
	kStart := off + nodeHeaderSize + height*4
	return a.buf[kStart : kStart+keyLen]
}

func (a *arena) nodeValue(off uint32) []byte {
	keyLen := binary.LittleEndian.Uint32(a.buf[off : off+4])
	valLen := binary.LittleEndian.Uint32(a.buf[off+4 : off+8])
	height := binary.LittleEndian.Uint32(a.buf[off+8 : off+12])
	vStart := off + nodeHeaderSize + height*4 + keyLen
	return a.buf[vStart : vStart+valLen]
}

func (a *arena) nextSlot(off uint32, level int) *atomic.Uint32 {
	pos := off + nodeHeaderSize + uint32(level)*4
	return (*atomic.Uint32)(unsafe.Pointer(&a.buf[pos]))
}

func (a *arena) getNext(off uint32, level int) uint32 {
	return a.nextSlot(off, level).Load()
}

func (a *arena) setNext(off uint32, level int, next uint32) {
	a.nextSlot(off, level).Store(next)
}
