package model

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/LystranG/cairnkv"
	"github.com/LystranG/cairnkv/vfs"
)

var (
	flagModelSteps    = flag.Int("model-steps", 1200, "number of random operations per seed in TestModelDifferential")
	flagModelDuration = flag.Duration("model-duration", 0, "when > 0, keep running random seeds until this duration elapses")
)

type trackedSnapshot struct {
	snap  *cairnkv.Snapshot
	model *OrderedModel
}

// TestModelDifferential 用自建有序参考模型执行 17 项随机操作对拍，覆盖：
// Set / Delete / Batch / Get / Iter(First, Last, Next, Prev, SeekGE, SeekLT, 方向切换, [lower,upper)) /
// Snapshot(创建、点查、迭代、关闭) / Flush / Reopen / 切换 SyncMode。
func TestModelDifferential(t *testing.T) {
	if *flagModelDuration > 0 {
		deadline := time.Now().Add(*flagModelDuration)
		seed := uint64(1)
		for time.Now().Before(deadline) {
			runModelSeed(t, seed, *flagModelSteps)
			seed++
		}
		t.Logf("completed %d random model seeds in %s", seed-1, *flagModelDuration)
		return
	}
	for _, seed := range []uint64{1, 7, 42} {
		runModelSeed(t, seed, *flagModelSteps)
	}
}

func runModelSeed(t *testing.T, seed uint64, steps int) {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, seed^0xabcdef0123456789))
	mem := vfs.NewMem()
	modes := []cairnkv.SyncMode{cairnkv.SyncGroupCommit, cairnkv.SyncAlways, cairnkv.NoSync}

	openDB := func(mode cairnkv.SyncMode) *cairnkv.DB {
		db, err := cairnkv.Open("/modeldb", &cairnkv.Options{
			VFS:          mem,
			SyncMode:     mode,
			MemTableSize: 64 << 10, // 小表频繁触发 W1–W4 轮换与多表归并
		})
		if err != nil {
			t.Fatalf("seed=%d Open: %v", seed, err)
		}
		return db
	}

	curMode := modes[rng.IntN(len(modes))]
	db := openDB(curMode)
	ref := NewOrderedModel()
	var snaps []*trackedSnapshot

	closeAllSnaps := func() {
		for _, s := range snaps {
			_ = s.snap.Close()
		}
		snaps = nil
	}
	defer func() {
		closeAllSnaps()
		_ = db.Close()
	}()

	keyPool := make([][]byte, 48)
	for i := range keyPool {
		if i == 0 {
			keyPool[i] = []byte{} // 包含空键边界
		} else {
			keyPool[i] = fmt.Appendf(nil, "k%02d", i)
		}
	}
	randKey := func() []byte { return keyPool[rng.IntN(len(keyPool))] }
	randVal := func() []byte {
		n := rng.IntN(64)
		b := make([]byte, n)
		for i := range b {
			b[i] = byte('a' + rng.IntN(26))
		}
		return b
	}
	randWriteOpts := func() *cairnkv.WriteOptions {
		if rng.IntN(4) == 0 {
			return nil
		}
		return &cairnkv.WriteOptions{Sync: modes[rng.IntN(len(modes))]}
	}

	for step := 1; step <= steps; step++ {
		op := rng.IntN(17)
		switch op {
		case 0, 1, 2: // Set
			k, v := randKey(), randVal()
			if err := db.Set(k, v, randWriteOpts()); err != nil {
				t.Fatalf("seed=%d step=%d Set: %v", seed, step, err)
			}
			ref.Set(k, v)

		case 3, 4: // Delete
			k := randKey()
			if err := db.Delete(k, randWriteOpts()); err != nil {
				t.Fatalf("seed=%d step=%d Delete: %v", seed, step, err)
			}
			ref.Delete(k)

		case 5, 6: // Batch Apply（含多条 Set 与 Delete）
			b := db.NewBatch()
			nOps := 1 + rng.IntN(6)
			type bOp struct {
				del bool
				k   []byte
				v   []byte
			}
			var applied []bOp
			for range nOps {
				k := randKey()
				if rng.IntN(3) == 0 {
					b.Delete(k)
					applied = append(applied, bOp{del: true, k: k})
				} else {
					v := randVal()
					b.Set(k, v)
					applied = append(applied, bOp{k: k, v: v})
				}
			}
			if err := db.Apply(b, randWriteOpts()); err != nil {
				t.Fatalf("seed=%d step=%d Apply: %v", seed, step, err)
			}
			for _, a := range applied {
				if a.del {
					ref.Delete(a.k)
				} else {
					ref.Set(a.k, a.v)
				}
			}

		case 7: // Get 点查
			k := randKey()
			checkGet(t, seed, step, db.Get, ref, k)

		case 8: // Iter First + Next（带随机边界）
			lower, upper := randBounds(rng, keyPool)
			checkIterForward(t, seed, step, db, nil, ref, lower, upper)

		case 9: // Iter Last + Prev（带随机边界）
			lower, upper := randBounds(rng, keyPool)
			checkIterBackward(t, seed, step, db, nil, ref, lower, upper)

		case 10: // Iter SeekGE + 方向切换（Next / Prev）
			lower, upper := randBounds(rng, keyPool)
			target := randKey()
			checkIterSeekGE(t, seed, step, db, ref, target, lower, upper)

		case 11: // Iter SeekLT + 方向切换（Prev / Next）
			lower, upper := randBounds(rng, keyPool)
			target := randKey()
			checkIterSeekLT(t, seed, step, db, ref, target, lower, upper)

		case 12: // 创建 Snapshot
			if len(snaps) < 4 {
				s, err := db.NewSnapshot()
				if err != nil {
					t.Fatalf("seed=%d step=%d NewSnapshot: %v", seed, step, err)
				}
				snaps = append(snaps, &trackedSnapshot{snap: s, model: ref.Clone()})
			}

		case 13: // Snapshot Get & Iter 对拍
			if len(snaps) > 0 {
				ts := snaps[rng.IntN(len(snaps))]
				checkGet(t, seed, step, ts.snap.Get, ts.model, randKey())
				lower, upper := randBounds(rng, keyPool)
				checkIterForward(t, seed, step, db, ts.snap, ts.model, lower, upper)
			}

		case 14: // 关闭 Snapshot
			if len(snaps) > 0 {
				idx := rng.IntN(len(snaps))
				if err := snaps[idx].snap.Close(); err != nil {
					t.Fatalf("seed=%d step=%d Snapshot.Close: %v", seed, step, err)
				}
				snaps = append(snaps[:idx], snaps[idx+1:]...)
			}

		case 15: // Flush
			if err := db.Flush(); err != nil {
				t.Fatalf("seed=%d step=%d Flush: %v", seed, step, err)
			}

		case 16: // Reopen + 切换 SyncMode（每约 17 步或随机触发）
			if rng.IntN(3) == 0 {
				closeAllSnaps()
				if err := db.Close(); err != nil {
					t.Fatalf("seed=%d step=%d Close before reopen: %v", seed, step, err)
				}
				curMode = modes[rng.IntN(len(modes))]
				db = openDB(curMode)
				checkIterForward(t, seed, step, db, nil, ref, nil, nil)
				checkIterBackward(t, seed, step, db, nil, ref, nil, nil)
			}
		}

		// 每 100 步全量正反向对拍 + 全部活跃快照对拍。
		if step%100 == 0 {
			checkIterForward(t, seed, step, db, nil, ref, nil, nil)
			checkIterBackward(t, seed, step, db, nil, ref, nil, nil)
			for _, ts := range snaps {
				checkIterForward(t, seed, step, db, ts.snap, ts.model, nil, nil)
			}
		}
	}
}

// TestModelConcurrentRace 在 -race 下同时运行多写者、多读者、多迭代器与快照，确保无数据竞争。
func TestModelConcurrentRace(t *testing.T) {
	mem := vfs.NewMem()
	db, err := cairnkv.Open("/racedb", &cairnkv.Options{
		VFS:          mem,
		MemTableSize: 64 << 10,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	var wg sync.WaitGroup
	// 4 个并发写入协程（触发组提交与 WAL 轮换）。
	for w := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(id+100), uint64(id+200)))
			for i := range 120 {
				k := fmt.Appendf(nil, "k%03d", rng.IntN(64))
				v := fmt.Appendf(nil, "w%d-%d", id, i)
				if i%5 == 0 {
					_ = db.Delete(k, nil)
				} else {
					_ = db.Set(k, v, nil)
				}
				if i%40 == 0 {
					_ = db.Flush()
				}
			}
		}(w)
	}
	// 4 个并发读/迭代/快照协程。
	for r := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 80 {
				_, _ = db.Get(fmt.Appendf(nil, "k%03d", i%64))
				snap, err := db.NewSnapshot()
				if err != nil {
					continue
				}
				it, err := snap.NewIter(&cairnkv.IterOptions{LowerBound: []byte("k010"), UpperBound: []byte("k050")})
				if err == nil {
					if i%2 == 0 {
						for ok := it.First(); ok; ok = it.Next() {
							_, _ = it.Value()
						}
					} else {
						for ok := it.Last(); ok; ok = it.Prev() {
							_, _ = it.Value()
						}
					}
					_ = it.Close()
				}
				_ = snap.Close()
			}
		}(r)
	}
	wg.Wait()
}

func randBounds(rng *rand.Rand, pool [][]byte) (lower, upper []byte) {
	if rng.IntN(2) == 0 {
		lower = pool[rng.IntN(len(pool))]
	}
	if rng.IntN(2) == 0 {
		upper = pool[rng.IntN(len(pool))]
	}
	if lower != nil && upper != nil && bytes.Compare(lower, upper) > 0 {
		lower, upper = upper, lower
	}
	return lower, upper
}

func checkGet(t *testing.T, seed uint64, step int, getFn func([]byte) ([]byte, error), ref *OrderedModel, key []byte) {
	t.Helper()
	got, err := getFn(key)
	want, ok := ref.Get(key)
	if !ok {
		if !errors.Is(err, cairnkv.ErrNotFound) {
			t.Fatalf("seed=%d step=%d Get(%q) = (%q, %v), want ErrNotFound", seed, step, key, got, err)
		}
		return
	}
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("seed=%d step=%d Get(%q) = (%q, %v), want (%q, nil)", seed, step, key, got, err, want)
	}
}

func checkIterForward(t *testing.T, seed uint64, step int, db *cairnkv.DB, snap *cairnkv.Snapshot, ref *OrderedModel, lower, upper []byte) {
	t.Helper()
	it, err := db.NewIter(&cairnkv.IterOptions{LowerBound: lower, UpperBound: upper, Snapshot: snap})
	if err != nil {
		t.Fatalf("seed=%d step=%d NewIter: %v", seed, step, err)
	}
	defer it.Close()

	want := ref.Range(lower, upper)
	var got []kv
	for ok := it.First(); ok; ok = it.Next() {
		v, err := it.Value()
		if err != nil {
			t.Fatalf("seed=%d step=%d Value: %v", seed, step, err)
		}
		got = append(got, kv{key: bytes.Clone(it.Key()), val: bytes.Clone(v)})
	}
	if err := it.Error(); err != nil {
		t.Fatalf("seed=%d step=%d Iter.Error: %v", seed, step, err)
	}
	assertKVSliceEqual(t, seed, step, "forward", got, want)
}

func checkIterBackward(t *testing.T, seed uint64, step int, db *cairnkv.DB, snap *cairnkv.Snapshot, ref *OrderedModel, lower, upper []byte) {
	t.Helper()
	it, err := db.NewIter(&cairnkv.IterOptions{LowerBound: lower, UpperBound: upper, Snapshot: snap})
	if err != nil {
		t.Fatalf("seed=%d step=%d NewIter: %v", seed, step, err)
	}
	defer it.Close()

	wantFwd := ref.Range(lower, upper)
	want := make([]kv, len(wantFwd))
	for i := range wantFwd {
		want[i] = wantFwd[len(wantFwd)-1-i]
	}
	var got []kv
	for ok := it.Last(); ok; ok = it.Prev() {
		v, err := it.Value()
		if err != nil {
			t.Fatalf("seed=%d step=%d Value: %v", seed, step, err)
		}
		got = append(got, kv{key: bytes.Clone(it.Key()), val: bytes.Clone(v)})
	}
	if err := it.Error(); err != nil {
		t.Fatalf("seed=%d step=%d Iter.Error: %v", seed, step, err)
	}
	assertKVSliceEqual(t, seed, step, "backward", got, want)
}

func checkIterSeekGE(t *testing.T, seed uint64, step int, db *cairnkv.DB, ref *OrderedModel, target, lower, upper []byte) {
	t.Helper()
	it, err := db.NewIter(&cairnkv.IterOptions{LowerBound: lower, UpperBound: upper})
	if err != nil {
		t.Fatalf("seed=%d step=%d NewIter: %v", seed, step, err)
	}
	defer it.Close()

	ok := it.SeekGE(target)
	want, wantOK := ref.SeekGE(target, lower, upper)
	if ok != wantOK {
		t.Fatalf("seed=%d step=%d SeekGE(%q) [%q,%q) ok=%v want=%v", seed, step, target, lower, upper, ok, wantOK)
	}
	if !ok {
		return
	}
	v, _ := it.Value()
	if !bytes.Equal(it.Key(), want.key) || !bytes.Equal(v, want.val) {
		t.Fatalf("seed=%d step=%d SeekGE(%q) = (%q,%q), want (%q,%q)", seed, step, target, it.Key(), v, want.key, want.val)
	}
	// 顺便测一次方向切换：Prev 后再 Next 应回到同一键（若存在前驱）。
	if prevOK := it.Prev(); prevOK {
		prevWant, prevWantOK := ref.SeekLT(want.key, lower, upper)
		if !prevWantOK || !bytes.Equal(it.Key(), prevWant.key) {
			t.Fatalf("seed=%d step=%d Prev after SeekGE got %q, want (%q, %v)", seed, step, it.Key(), prevWant.key, prevWantOK)
		}
		if !it.Next() || !bytes.Equal(it.Key(), want.key) {
			t.Fatalf("seed=%d step=%d Next after Prev got %q, want %q", seed, step, it.Key(), want.key)
		}
	}
}

func checkIterSeekLT(t *testing.T, seed uint64, step int, db *cairnkv.DB, ref *OrderedModel, target, lower, upper []byte) {
	t.Helper()
	it, err := db.NewIter(&cairnkv.IterOptions{LowerBound: lower, UpperBound: upper})
	if err != nil {
		t.Fatalf("seed=%d step=%d NewIter: %v", seed, step, err)
	}
	defer it.Close()

	ok := it.SeekLT(target)
	want, wantOK := ref.SeekLT(target, lower, upper)
	if ok != wantOK {
		t.Fatalf("seed=%d step=%d SeekLT(%q) [%q,%q) ok=%v want=%v", seed, step, target, lower, upper, ok, wantOK)
	}
	if !ok {
		return
	}
	v, _ := it.Value()
	if !bytes.Equal(it.Key(), want.key) || !bytes.Equal(v, want.val) {
		t.Fatalf("seed=%d step=%d SeekLT(%q) = (%q,%q), want (%q,%q)", seed, step, target, it.Key(), v, want.key, want.val)
	}
}

func assertKVSliceEqual(t *testing.T, seed uint64, step int, label string, got, want []kv) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("seed=%d step=%d %s len=%d want=%d", seed, step, label, len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i].key, want[i].key) || !bytes.Equal(got[i].val, want[i].val) {
			t.Fatalf("seed=%d step=%d %s[%d] = (%q,%q), want (%q,%q)",
				seed, step, label, i, got[i].key, got[i].val, want[i].key, want[i].val)
		}
	}
}
