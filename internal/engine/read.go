package engine

import (
	"sync/atomic"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/memtable"
)

// readState 是读侧共享的不可变视图：mems[0] 是活跃表，其余按从新到旧排列的 immutable 表（D02 §3.3）。
// 每次轮换构造新的 readState 并在单指针 RWMutex 下替换，读者只通过引用计数保活。
type readState struct {
	mems []*memtable.MemTable
	refs atomic.Int32
}

func newReadState(active *memtable.MemTable, immutables []*memtable.MemTable) *readState {
	mems := make([]*memtable.MemTable, 0, 1+len(immutables))
	if active != nil {
		active.RefReader()
		mems = append(mems, active)
	}
	// immutables 切片按「最老在前、最新在后」存，读路径按「最新在前」遍历。
	for i := len(immutables) - 1; i >= 0; i-- {
		immutables[i].RefReader()
		mems = append(mems, immutables[i])
	}
	rs := &readState{mems: mems}
	rs.refs.Store(1)
	return rs
}

func (rs *readState) ref() {
	rs.refs.Add(1)
}

func (rs *readState) unref() {
	if rs.refs.Add(-1) == 0 {
		for _, m := range rs.mems {
			m.UnrefReader()
		}
	}
}

func (db *DB) loadReadState() *readState {
	db.readStateMu.RLock()
	rs := db.readState
	if rs != nil {
		rs.ref()
	}
	db.readStateMu.RUnlock()
	return rs
}

// installReadStateLocked 用新的 readState 替换旧指针并释放引擎自身对旧视图的那次引用。
// 调用方须持有 versionMu（或在 Open/Close 单线程阶段调用）。
func (db *DB) installReadStateLocked(next *readState) {
	db.readStateMu.Lock()
	old := db.readState
	db.readState = next
	db.readStateMu.Unlock()
	if old != nil {
		old.unref()
	}
}

// Get 按当前 visibleSeq 点查 key（DU §4.3、S-05）。
func (db *DB) Get(key []byte) ([]byte, error) {
	if err := db.checkUsable(); err != nil {
		return nil, err
	}
	seq := db.visibleSeq.Load()
	return db.getAt(key, seq)
}

func (db *DB) getAt(key []byte, seq uint64) ([]byte, error) {
	if err := db.checkUsable(); err != nil {
		return nil, err
	}
	rs := db.loadReadState()
	if rs == nil {
		return nil, base.ErrClosed
	}
	defer rs.unref()

	for _, m := range rs.mems {
		val, found, deleted := m.Get(key, seq)
		if found {
			if deleted {
				return nil, base.ErrNotFound
			}
			return val, nil
		}
	}
	return nil, base.ErrNotFound
}
