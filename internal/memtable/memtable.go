package memtable

import (
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
)

// ErrArenaFull 是内部错误（SC-20 降为内部错误）：仅当调用方未按 L4/§3.2 轮换而直接超额预留时返回。
var ErrArenaFull = errors.New("memtable: arena full")

// State 表示内存表生命周期的五个状态（DU §5.1）。
type State uint8

const (
	StateActive    State = iota // 接收新写入
	StateImmutable              // 已冻结，等待刷盘
	StateFlushing               // 刷盘协程正在写出 SSTable
	StateFlushed                // 已登记进 MANIFEST，等待 readerRefs 归零
	StateFreed                  // 已释放
)

// Footprint 返回一条写入操作在内存表中的估算占用字节数（SC-53、DU §2.5）。
func Footprint(keyLen, valLen int) int {
	return keyLen + valLen + EntryOverhead
}

// MemTable 是单写者、多读者的有序内存表，同时承载冻结状态机与双引用计数（DU §5.1）。
type MemTable struct {
	skl       *skiplist
	cmp       base.Comparer
	capacity  int
	walNum    uint64
	reserved  atomic.Int64 // 已通过 Prepare 预留的估算字节数（INV-3）
	used      atomic.Int64 // 实际消耗的 arena 字节数（不含头节点）
	entries   atomic.Int64
	state     atomic.Uint32
	writerRef atomic.Int32 // INV-2：写 WAL 前获取，apply 完归还
	readerRef atomic.Int32 // readState / 快照 / 迭代器持有
}

// New 创建一张容量为 capacity 字节、绑定到 walNum 的活跃内存表。
func New(capacity int, walNum uint64, cmp base.Comparer) *MemTable {
	if cmp == nil {
		cmp = base.DefaultComparer
	}
	if capacity < EntryOverhead {
		capacity = EntryOverhead
	}
	m := &MemTable{
		skl:      newSkiplist(capacity, cmp),
		cmp:      cmp,
		capacity: capacity,
		walNum:   walNum,
	}
	m.state.Store(uint32(StateActive))
	return m
}

// Prepare 在写 WAL 之前预留 footprint 字节估算空间（INV-3、DU §3.1 L6）。
// durability: define INV-3
func (m *MemTable) Prepare(footprint int) error {
	if footprint < 0 {
		return fmt.Errorf("%w: negative footprint %d", ErrArenaFull, footprint)
	}
	cur := m.reserved.Load()
	if cur+int64(footprint) > int64(m.capacity) {
		return ErrArenaFull
	}
	m.reserved.Store(cur + int64(footprint))
	return nil
}

// Add 向内存表写入一条数据键与值（单写者），并断言单条实际 arena 占用不超过 SC-53 上限。
func (m *MemTable) Add(userKey []byte, seq uint64, kind keys.Kind, value []byte) {
	consumed := m.skl.add(userKey, seq, kind, value)
	limit := Footprint(len(userKey), len(value))
	if consumed > limit {
		panic(fmt.Sprintf("memtable: entry consumed %d bytes > limit %d (SC-53 violated)", consumed, limit))
	}
	m.used.Add(int64(consumed))
	m.entries.Add(1)
}

// Get 在快照序号 snapshotSeq 下点查 userKey（DU §4.3）：
//   - 若命中 Set，返回 (val副本, found=true, deleted=false)；
//   - 若命中 Delete，返回 (nil, found=true, deleted=true)，调用方应停止向下查找并返回 ErrNotFound；
//   - 若本表无该键的可见版本，返回 (nil, found=false, deleted=false)。
func (m *MemTable) Get(userKey []byte, snapshotSeq uint64) (val []byte, found bool, deleted bool) {
	target := keys.MakeSeekKey(userKey, snapshotSeq)
	off := m.skl.findGE(target)
	if off == 0 {
		return nil, false, false
	}
	ikey := m.skl.arena.nodeKey(off)
	if m.cmp.Compare(keys.UserKey(ikey), userKey) != 0 {
		return nil, false, false
	}
	_, kind := keys.ParseTrailer(keys.Trailer(ikey))
	if kind == keys.KindDelete {
		return nil, true, true
	}
	v := m.skl.arena.nodeValue(off)
	// 复制返回值，避免调用方修改影响 arena 不可变字节。
	return append([]byte(nil), v...), true, false
}

// NewIter 返回按 InternalCompare 顺序遍历本表的迭代器。
func (m *MemTable) NewIter() *Iterator {
	m.RefReader()
	return &Iterator{m: m}
}

// WALNum 返回与本内存表一一对应的 WAL 文件号（DU §5.1）。
func (m *MemTable) WALNum() uint64 { return m.walNum }

// Capacity 返回本表允许预留的容量上限（字节）。
func (m *MemTable) Capacity() int { return m.capacity }

// ReservedBytes 返回已预留的估算字节数。
func (m *MemTable) ReservedBytes() int { return int(m.reserved.Load()) }

// RemainingCapacity 返回尚可预留的剩余容量。
func (m *MemTable) RemainingCapacity() int {
	rem := int64(m.capacity) - m.reserved.Load()
	if rem < 0 {
		return 0
	}
	return int(rem)
}

// UsedBytes 返回实际消耗的 arena 字节数。
func (m *MemTable) UsedBytes() int { return int(m.used.Load()) }

// Empty 报告本表是否尚未写入任何条目。
func (m *MemTable) Empty() bool { return m.entries.Load() == 0 }

// RefWriter 在写 WAL 之前获取写引用（INV-2、DU §3.1 L6）。
// durability: define INV-2
func (m *MemTable) RefWriter() { m.writerRef.Add(1) }

// UnrefWriter 在本组完成或失败退出时归还写引用（DU §3.1 L11）。
func (m *MemTable) UnrefWriter() {
	if m.writerRef.Add(-1) < 0 {
		panic("memtable: negative writerRefs")
	}
}

// WriterRefs 返回当前未归还的写引用计数。
func (m *MemTable) WriterRefs() int32 { return m.writerRef.Load() }

// ReadyForFlush 报告本表是否满足可刷盘条件（writerRefs == 0，INV-2）。
func (m *MemTable) ReadyForFlush() bool { return m.writerRef.Load() == 0 }

// RefReader 增加读引用计数。
func (m *MemTable) RefReader() { m.readerRef.Add(1) }

// UnrefReader 归还读引用；若表已刷盘且读引用归零则转入 StateFreed（DU §5.1）。
func (m *MemTable) UnrefReader() {
	n := m.readerRef.Add(-1)
	if n < 0 {
		panic("memtable: negative readerRefs")
	}
	if n == 0 && State(m.state.Load()) == StateFlushed {
		m.state.CompareAndSwap(uint32(StateFlushed), uint32(StateFreed))
	}
}

// ReaderRefs 返回当前读引用计数。
func (m *MemTable) ReaderRefs() int32 { return m.readerRef.Load() }

// State 返回当前生命周期状态。
func (m *MemTable) State() State { return State(m.state.Load()) }

// SetState 推进内存表状态（DU §5.1）；切入 StateFlushing 时断言 writerRefs == 0（INV-2）。
func (m *MemTable) SetState(next State) {
	if next == StateFlushing && m.writerRef.Load() != 0 {
		panic("memtable: entering flushing state with non-zero writerRefs (INV-2 violated)")
	}
	m.state.Store(uint32(next))
	if next == StateFlushed && m.readerRef.Load() == 0 {
		m.state.CompareAndSwap(uint32(StateFlushed), uint32(StateFreed))
	}
}
