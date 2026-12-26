package crash

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/LystranG/cairnkv"
	"github.com/LystranG/cairnkv/vfs"
)

type batchOp struct {
	del bool
	key []byte
	val []byte
}

type recordedBatch struct {
	ops []batchOp
}

// prefixState 表示顺序应用若干批次后的有序键值快照。
type prefixState struct {
	items []kvPair
}

type kvPair struct {
	key []byte
	val []byte
}

func (s *prefixState) clone() *prefixState {
	out := &prefixState{items: make([]kvPair, len(s.items))}
	for i, it := range s.items {
		out.items[i] = kvPair{key: bytes.Clone(it.key), val: bytes.Clone(it.val)}
	}
	return out
}

func (s *prefixState) apply(b recordedBatch) {
	for _, op := range b.ops {
		idx, found := slices.BinarySearchFunc(s.items, op.key, func(a kvPair, k []byte) int {
			return bytes.Compare(a.key, k)
		})
		if op.del {
			if found {
				s.items = slices.Delete(s.items, idx, idx+1)
			}
		} else {
			if found {
				s.items[idx].val = bytes.Clone(op.val)
			} else {
				s.items = slices.Insert(s.items, idx, kvPair{key: bytes.Clone(op.key), val: bytes.Clone(op.val)})
			}
		}
	}
}

func (s *prefixState) equal(other []kvPair) bool {
	if len(s.items) != len(other) {
		return false
	}
	for i := range s.items {
		if !bytes.Equal(s.items[i].key, other[i].key) || !bytes.Equal(s.items[i].val, other[i].val) {
			return false
		}
	}
	return true
}

// prefixTracker 维护 DU §11.1 定义的 S₀、B₁..Bₙ、已承诺持久下标 K、进程崩溃已确认下标 ackedProc，
// 以及非毒化失败批次的禁止键集合（用于校验 PC-2）。
type prefixTracker struct {
	base          *prefixState
	batches       []recordedBatch
	durableIdx    int      // K：已承诺持久的最后一个批次下标（0 表示无）
	ackedProcIdx  int      // 进程崩溃下必须保留的最后确认批次下标（含 NoSync）
	forbiddenKeys [][]byte // 收到非毒化错误的批次中的键（绝不可出现）
	crashPoints   int
	statesChecked int
	nestedChecked int
}

func newPrefixTracker() *prefixTracker {
	return &prefixTracker{base: &prefixState{}}
}

// snapshotPrefixStates 返回下标 0..len(batches) 对应的全部合法前缀状态。
func (tr *prefixTracker) prefixStates() []*prefixState {
	out := make([]*prefixState, len(tr.batches)+1)
	cur := tr.base.clone()
	out[0] = cur.clone()
	for i, b := range tr.batches {
		cur.apply(b)
		out[i+1] = cur.clone()
	}
	return out
}

// verifyState 在崩溃后的 crashed MemFS 上执行 Open 并检验 PC-1..PC-4；
// depth == 1 时还在本次 Open 自身执行的关键操作上注入深度 2 的嵌套崩溃（DU §11.2）。
func (tr *prefixTracker) verifyState(
	t *testing.T,
	dir string,
	memTableSize int,
	crashed *vfs.MemFS,
	mode vfs.CrashMode,
	label string,
	minDurable int,
	minProc int,
	prefixes []*prefixState,
	depth int,
) {
	t.Helper()
	tr.statesChecked++

	// 深度 1：在本次恢复 Open 自身执行的崩溃点上继续采样深度 2 的嵌套崩溃（DU §11.2）。
	type nestedPoint struct {
		op     vfs.Op
		before *vfs.MemFS
	}
	var nested []nestedPoint
	if depth == 1 {
		crashed.SetCrashHook(func(op vfs.Op, before *vfs.MemFS) {
			nested = append(nested, nestedPoint{op: op, before: before})
		})
	}

	// durability: define PC-3
	db, err := cairnkv.Open(dir, &cairnkv.Options{
		VFS:          crashed,
		MemTableSize: memTableSize,
	})
	crashed.SetCrashHook(nil)
	if err != nil {
		t.Fatalf("[depth=%d %s] PC-3 violated: Open failed on crashed state: %v", depth, label, err)
	}

	got := dumpAll(t, db)
	if err := db.Close(); err != nil {
		t.Fatalf("[depth=%d %s] Close after recovery: %v", depth, label, err)
	}

	// durability: define PC-2
	for _, fk := range tr.forbiddenKeys {
		for _, kv := range got {
			if bytes.Equal(kv.key, fk) {
				t.Fatalf("[depth=%d %s] PC-2 violated: non-poison-rejected key %q appeared after recovery", depth, label, fk)
			}
		}
	}

	// durability: define PC-1
	matchedK := -1
	for k := minDurable; k < len(prefixes); k++ {
		if prefixes[k].equal(got) {
			matchedK = k
			break
		}
	}
	if matchedK < 0 {
		t.Fatalf("[depth=%d %s] PC-1 violated: recovered state (%d keys) does not match any prefix k in [%d, %d]",
			depth, label, len(got), minDurable, len(prefixes)-1)
	}

	// durability: define PC-4
	if mode == vfs.ProcessCrash && matchedK < minProc {
		t.Fatalf("[depth=%d %s] PC-4 violated: ProcessCrash recovered prefix k=%d < ackedProc=%d",
			depth, label, matchedK, minProc)
	}

	// 执行深度 2 嵌套崩溃校验。
	if depth == 1 {
		for idx, np := range nested {
			for _, subMode := range []vfs.CrashMode{
				vfs.SystemCrash,
				vfs.AllVisibleCrash,
				vfs.RandomPagesCrash,
				vfs.RandomDirOpsCrash,
				vfs.ProcessCrash,
			} {
				subClone := np.before.CrashCloneWithSeed(subMode, uint64(idx*13+int(subMode)+1))
				tr.nestedChecked++
				// 对嵌套崩溃，原崩溃状态已经丢弃了未持久数据，所以只要求 Open 成功且状态仍在 [minDurable, n] 前缀内；
				// 进程崩溃嵌套系统崩溃时按系统崩溃语义（DU §11.1）。
				subModeForCheck := subMode
				if mode != vfs.ProcessCrash {
					subModeForCheck = vfs.SystemCrash
				}
				tr.verifyState(
					t, dir, memTableSize, subClone, subModeForCheck,
					fmt.Sprintf("%s -> nested[%d %s mode=%d]", label, idx, np.op.Kind, subMode),
					minDurable, minProc, prefixes, 2,
				)
			}
		}
	}
}

func dumpAll(t *testing.T, db *cairnkv.DB) []kvPair {
	t.Helper()
	it, err := db.NewIter(nil)
	if err != nil {
		t.Fatalf("NewIter: %v", err)
	}
	defer it.Close()
	var out []kvPair
	for ok := it.First(); ok; ok = it.Next() {
		v, err := it.Value()
		if err != nil {
			t.Fatalf("Iter.Value: %v", err)
		}
		out = append(out, kvPair{key: bytes.Clone(it.Key()), val: bytes.Clone(v)})
	}
	if err := it.Error(); err != nil {
		t.Fatalf("Iter.Error: %v", err)
	}
	return out
}
