package engine

import (
	"fmt"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
	"github.com/LystranG/cairnkv/internal/memtable"
)

// Iterator 是用户级有序范围迭代器，隐藏内部键细节、旧版本与删除墓碑（F-05、F-06）。
type Iterator interface {
	First() bool
	Last() bool
	SeekGE(key []byte) bool
	SeekLT(key []byte) bool
	Next() bool
	Prev() bool
	Key() []byte
	Value() ([]byte, error)
	Valid() bool
	Error() error
	Close() error
}

// dbIterator 在一组内存表上执行多路归并，按快照序号 snapSeq 折叠同一用户键的多个版本，
// 并按半开区间 [lower, upper) 过滤边界。
type dbIterator struct {
	db      *DB
	rs      *readState
	iters   []*memtable.Iterator
	cmp     base.Comparer
	snapSeq uint64
	lower   []byte // nil 表示无下界
	upper   []byte // nil 表示无上界

	valid   bool
	closed  bool
	err     error
	curKey  []byte
	curVal  []byte
	dir     iterDir
	lastRaw []byte // 用于 AS-1 严格全序断言
}

type iterDir uint8

const (
	dirNone iterDir = iota
	dirForward
	dirBackward
)

// NewIter 返回基于当前快照（或 o.Snapshot）的有序范围迭代器（DU §4.3）。
func (db *DB) NewIter(o *IterOptions) (Iterator, error) {
	if err := db.checkUsable(); err != nil {
		return nil, err
	}
	var snapSeq uint64
	var rs *readState
	var lower, upper []byte
	if o != nil {
		lower = cloneBound(o.LowerBound)
		upper = cloneBound(o.UpperBound)
		if o.Snapshot != nil {
			if err := o.Snapshot.checkUsable(); err != nil {
				return nil, err
			}
			snapSeq = o.Snapshot.seq
			rs = o.Snapshot.rs
			rs.ref()
		}
	}
	if rs == nil {
		snapSeq = db.visibleSeq.Load()
		rs = db.loadReadState()
		if rs == nil {
			return nil, base.ErrClosed
		}
	}
	iters := make([]*memtable.Iterator, len(rs.mems))
	for i, m := range rs.mems {
		iters[i] = m.NewIter()
	}
	return &dbIterator{
		db:      db,
		rs:      rs,
		iters:   iters,
		cmp:     db.cfg.Comparer,
		snapSeq: snapSeq,
		lower:   lower,
		upper:   upper,
	}, nil
}

func (it *dbIterator) checkReady() bool {
	if it.closed {
		it.valid = false
		it.err = base.ErrClosed
		return false
	}
	if err := it.db.checkUsable(); err != nil {
		it.valid = false
		it.err = err
		return false
	}
	return true
}

func cloneBound(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func (it *dbIterator) emptyRange() bool {
	return it.lower != nil && it.upper != nil && it.cmp.Compare(it.lower, it.upper) >= 0
}

func (it *dbIterator) First() bool {
	if !it.checkReady() {
		return false
	}
	it.err = nil
	it.lastRaw = nil
	it.dir = dirForward
	if it.emptyRange() {
		it.valid = false
		return false
	}
	if it.lower != nil {
		target := keys.MakeSeekKey(it.lower, keys.SeqMax)
		for _, sub := range it.iters {
			sub.SeekGE(target)
		}
	} else {
		for _, sub := range it.iters {
			sub.First()
		}
	}
	return it.advanceForward(nil, false)
}

func (it *dbIterator) SeekGE(key []byte) bool {
	if !it.checkReady() {
		return false
	}
	it.err = nil
	it.lastRaw = nil
	it.dir = dirForward
	startKey := key
	if it.lower != nil && it.cmp.Compare(startKey, it.lower) < 0 {
		startKey = it.lower
	}
	if it.upper != nil && it.cmp.Compare(startKey, it.upper) >= 0 {
		it.valid = false
		return false
	}
	target := keys.MakeSeekKey(startKey, keys.SeqMax)
	for _, sub := range it.iters {
		sub.SeekGE(target)
	}
	return it.advanceForward(nil, false)
}

func (it *dbIterator) Next() bool {
	if !it.checkReady() {
		return false
	}
	if !it.valid {
		return false
	}
	prevUserKey := append([]byte(nil), it.curKey...)
	if it.dir != dirForward {
		// 从反向切到正向：重新定位到严格大于 prevUserKey 的位置。
		it.lastRaw = nil
		it.dir = dirForward
		// trailer(0, 0) 排在 prevUserKey 所有合法版本之后，SeekGE 会跳过 prevUserKey 的全部版本。
		after := keys.MakeInternalKey(prevUserKey, 0, keys.KindInvalid)
		for _, sub := range it.iters {
			sub.SeekGE(after)
		}
		return it.advanceForward(prevUserKey, true)
	}
	return it.advanceForward(prevUserKey, true)
}

func (it *dbIterator) Last() bool {
	if !it.checkReady() {
		return false
	}
	it.err = nil
	it.lastRaw = nil
	it.dir = dirBackward
	if it.emptyRange() {
		it.valid = false
		return false
	}
	if it.upper != nil {
		target := keys.MakeSeekKey(it.upper, keys.SeqMax)
		for _, sub := range it.iters {
			sub.SeekLT(target)
		}
	} else {
		for _, sub := range it.iters {
			sub.Last()
		}
	}
	return it.advanceBackward(nil, false)
}

func (it *dbIterator) SeekLT(key []byte) bool {
	if !it.checkReady() {
		return false
	}
	it.err = nil
	it.lastRaw = nil
	it.dir = dirBackward
	limit := key
	if it.upper != nil && it.cmp.Compare(limit, it.upper) > 0 {
		limit = it.upper
	}
	if it.lower != nil && it.cmp.Compare(limit, it.lower) <= 0 {
		it.valid = false
		return false
	}
	target := keys.MakeSeekKey(limit, keys.SeqMax)
	for _, sub := range it.iters {
		sub.SeekLT(target)
	}
	return it.advanceBackward(nil, false)
}

func (it *dbIterator) Prev() bool {
	if !it.checkReady() {
		return false
	}
	if !it.valid {
		return false
	}
	prevUserKey := append([]byte(nil), it.curKey...)
	if it.dir != dirBackward {
		// 从正向切到反向：用 SeekLT(prevUserKey, SeqMax) 跳到所有严格小于 prevUserKey 的条目。
		it.lastRaw = nil
		it.dir = dirBackward
		target := keys.MakeSeekKey(prevUserKey, keys.SeqMax)
		for _, sub := range it.iters {
			sub.SeekLT(target)
		}
		return it.advanceBackward(prevUserKey, true)
	}
	return it.advanceBackward(prevUserKey, true)
}

// advanceForward 在所有子迭代器当前位置中选出最小内部键，应用快照与墓碑折叠，找出下一条可见用户键。
func (it *dbIterator) advanceForward(skipUserKey []byte, hasSkip bool) bool {
	for {
		minIdx := -1
		var minKey []byte
		for i, sub := range it.iters {
			if !sub.Valid() {
				continue
			}
			k := sub.InternalKey()
			if minIdx < 0 || keys.InternalCompare(it.cmp, k, minKey) < 0 {
				minIdx = i
				minKey = k
			}
		}
		if minIdx < 0 {
			it.valid = false
			return false
		}
		// AS-1：断言多路归并产出的内部键严格符合 InternalCompare 全序。
		if it.lastRaw != nil && keys.InternalCompare(it.cmp, it.lastRaw, minKey) >= 0 {
			panic(fmt.Sprintf("engine: AS-1 violated in forward merge: %x >= %x", it.lastRaw, minKey))
		}
		it.lastRaw = append(it.lastRaw[:0], minKey...)

		uk := keys.UserKey(minKey)
		seq, kind := keys.ParseTrailer(keys.Trailer(minKey))
		val := it.iters[minIdx].Value()
		it.iters[minIdx].Next()

		if it.upper != nil && it.cmp.Compare(uk, it.upper) >= 0 {
			it.valid = false
			return false
		}
		if seq > it.snapSeq {
			continue
		}
		if hasSkip && it.cmp.Compare(uk, skipUserKey) == 0 {
			continue
		}
		if kind == keys.KindDelete {
			// 命中该用户键在快照下最新的墓碑：跳过该键的所有更旧版本。
			skipUserKey = append(skipUserKey[:0], uk...)
			hasSkip = true
			continue
		}
		it.curKey = append(it.curKey[:0], uk...)
		it.curVal = append(it.curVal[:0], val...)
		it.valid = true
		return true
	}
}

// advanceBackward 在反向扫描时选出最大内部键，并收集同一用户键在 snapSeq 下的最新版本。
// 反向遇到同键时是从旧版本走到新版本（因为 trailer 降序排在前面的是新版本），
// 所以必须把该用户键的全部可见版本扫完，保留 seq 最大的那一条来判断 Set 还是 Delete。
func (it *dbIterator) advanceBackward(skipUserKey []byte, hasSkip bool) bool {
	for {
		maxIdx := -1
		var maxKey []byte
		for i, sub := range it.iters {
			if !sub.Valid() {
				continue
			}
			k := sub.InternalKey()
			if maxIdx < 0 || keys.InternalCompare(it.cmp, k, maxKey) > 0 {
				maxIdx = i
				maxKey = k
			}
		}
		if maxIdx < 0 {
			it.valid = false
			return false
		}

		// 检查是否越过下界。
		candidateUK := append([]byte(nil), keys.UserKey(maxKey)...)
		if it.lower != nil && it.cmp.Compare(candidateUK, it.lower) < 0 {
			it.valid = false
			return false
		}

		// 消费所有用户键等于 candidateUK 的条目，同时跟踪可见的最新版本。
		var (
			foundVisible bool
			bestSeq      uint64
			bestKind     keys.Kind
			bestVal      []byte
		)
		for {
			curIdx := -1
			var curMax []byte
			for i, sub := range it.iters {
				if !sub.Valid() {
					continue
				}
				k := sub.InternalKey()
				if curIdx < 0 || keys.InternalCompare(it.cmp, k, curMax) > 0 {
					curIdx = i
					curMax = k
				}
			}
			if curIdx < 0 || it.cmp.Compare(keys.UserKey(curMax), candidateUK) != 0 {
				break
			}
			// AS-1：反向归并同样断言内部键严格单调递减。
			if it.lastRaw != nil && keys.InternalCompare(it.cmp, it.lastRaw, curMax) <= 0 {
				panic(fmt.Sprintf("engine: AS-1 violated in backward merge: %x <= %x", it.lastRaw, curMax))
			}
			it.lastRaw = append(it.lastRaw[:0], curMax...)

			seq, kind := keys.ParseTrailer(keys.Trailer(curMax))
			val := it.iters[curIdx].Value()
			it.iters[curIdx].Prev()

			if seq <= it.snapSeq && (!foundVisible || seq > bestSeq) {
				foundVisible = true
				bestSeq = seq
				bestKind = kind
				bestVal = append(bestVal[:0], val...)
			}
		}

		if hasSkip && it.cmp.Compare(candidateUK, skipUserKey) == 0 {
			continue
		}
		if !foundVisible || bestKind == keys.KindDelete {
			continue
		}
		it.curKey = append(it.curKey[:0], candidateUK...)
		it.curVal = append(it.curVal[:0], bestVal...)
		it.valid = true
		return true
	}
}

func (it *dbIterator) Valid() bool {
	if it.closed || it.db.checkUsable() != nil {
		return false
	}
	return it.valid
}

func (it *dbIterator) Key() []byte {
	if !it.Valid() {
		return nil
	}
	return it.curKey
}

func (it *dbIterator) Value() ([]byte, error) {
	if !it.checkReady() {
		return nil, it.err
	}
	if !it.valid {
		return nil, it.err
	}
	return it.curVal, nil
}

func (it *dbIterator) Error() error {
	if it.closed {
		return base.ErrClosed
	}
	if err := it.db.checkUsable(); err != nil {
		return err
	}
	return it.err
}

func (it *dbIterator) Close() error {
	if it.closed {
		return nil
	}
	it.closed = true
	it.valid = false
	for _, sub := range it.iters {
		_ = sub.Close()
	}
	it.iters = nil
	if it.rs != nil {
		it.rs.unref()
		it.rs = nil
	}
	return nil
}
