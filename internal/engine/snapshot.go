package engine

import (
	"github.com/LystranG/cairnkv/internal/base"
)

// Snapshot 是只读时间点视图，固定创建时刻的 visibleSeq 与 readState（DU §4.3、SC-31、SC-52）。
// 调用方用完必须调用 Close()；未关闭的快照在 M3 会阻止旧版本回收。
type Snapshot struct {
	db     *DB
	seq    uint64
	rs     *readState
	id     uint64
	closed bool
}

// NewSnapshot 持 snapMu 登记当前 visibleSeq 并返回只读快照（SC-52、SC-65）。
func (db *DB) NewSnapshot() (*Snapshot, error) {
	if err := db.checkUsable(); err != nil {
		return nil, err
	}
	db.snapMu.Lock()
	defer db.snapMu.Unlock()
	// 持锁重查，避免与 Close 竞态。
	if err := db.checkUsable(); err != nil {
		return nil, err
	}
	seq := db.visibleSeq.Load()
	rs := db.loadReadState()
	if rs == nil {
		return nil, base.ErrClosed
	}
	db.nextSnapID++
	id := db.nextSnapID
	snap := &Snapshot{
		db:  db,
		seq: seq,
		rs:  rs,
		id:  id,
	}
	db.snapshots[id] = snap
	return snap, nil
}

func (s *Snapshot) checkUsable() error {
	if err := s.db.checkUsable(); err != nil {
		return err
	}
	s.db.snapMu.Lock()
	closed := s.closed
	s.db.snapMu.Unlock()
	if closed {
		return base.ErrClosed
	}
	return nil
}

// Seq 返回快照固定的可见序号。
func (s *Snapshot) Seq() uint64 { return s.seq }

// Get 在快照时间点下点查 key（DU §4.3）。
func (s *Snapshot) Get(key []byte) ([]byte, error) {
	if err := s.checkUsable(); err != nil {
		return nil, err
	}
	// 使用快照自身保活的 readState，避免受后续轮换或释放影响。
	for _, m := range s.rs.mems {
		val, found, deleted := m.Get(key, s.seq)
		if found {
			if deleted {
				return nil, base.ErrNotFound
			}
			return val, nil
		}
	}
	return nil, base.ErrNotFound
}

// NewIter 返回绑定到本快照的范围迭代器。
func (s *Snapshot) NewIter(o *IterOptions) (Iterator, error) {
	if err := s.checkUsable(); err != nil {
		return nil, err
	}
	opts := IterOptions{Snapshot: s}
	if o != nil {
		opts.LowerBound = o.LowerBound
		opts.UpperBound = o.UpperBound
	}
	return s.db.NewIter(&opts)
}

// Close 释放快照持有的 readState 引用并从活跃快照表注销（SC-31）。重复调用返回 nil。
func (s *Snapshot) Close() error {
	s.db.snapMu.Lock()
	if s.closed {
		s.db.snapMu.Unlock()
		return nil
	}
	s.closed = true
	delete(s.db.snapshots, s.id)
	rs := s.rs
	s.rs = nil
	s.db.snapMu.Unlock()
	if rs != nil {
		rs.unref()
	}
	return nil
}
