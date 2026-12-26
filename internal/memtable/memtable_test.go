package memtable

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
)

// TestINV3MaxBatchTinyEntriesFitsMemTable 验证 SC-53 / INV-3：
// 极小条目（1B 键 + 0B 值）组成的 MemTableSize/2 最大批次，在 Prepare 后必定能完全装入 arena。
func TestINV3MaxBatchTinyEntriesFitsMemTable(t *testing.T) {
	const memSize = 64 << 10 // 最小合法 MemTableSize = 64 KiB
	m := New(memSize, 2, base.DefaultComparer)

	// 单条估算 = 1 + 0 + 128 = 129B；半表可装下 32768 / 129 = 254 条，连续塞两批填满整张表。
	perEntry := Footprint(1, 0)
	maxBatchEntries := (memSize / 2) / perEntry
	batchFootprint := maxBatchEntries * perEntry

	seq := keys.SeqMin
	for round := range 2 {
		if err := m.Prepare(batchFootprint); err != nil {
			t.Fatalf("round %d Prepare(%d) failed: %v", round, batchFootprint, err)
		}
		for i := range maxBatchEntries {
			k := []byte{byte((round*maxBatchEntries + i) % 251)}
			m.Add(k, seq, keys.KindSet, nil)
			seq++
		}
	}
	if m.UsedBytes() > m.ReservedBytes() {
		t.Fatalf("UsedBytes %d > ReservedBytes %d", m.UsedBytes(), m.ReservedBytes())
	}
	// 超出容量时 Prepare 返回 ErrArenaFull。
	if err := m.Prepare(m.RemainingCapacity() + 1); !errors.Is(err, ErrArenaFull) {
		t.Fatalf("over-capacity Prepare err = %v, want ErrArenaFull", err)
	}
}

func TestGetSnapshotVisibilityAndDelete(t *testing.T) {
	ops := []struct {
		k    string
		seq  uint64
		kind keys.Kind
		v    string
	}{
		{"a", 10, keys.KindSet, "v1"},
		{"a", 12, keys.KindDelete, ""},
		{"a", 15, keys.KindSet, "v2"},
		{"", 11, keys.KindSet, "empty-key"},
		{"big", 13, keys.KindSet, string(bytes.Repeat([]byte("x"), 64<<10))},
	}
	// 大键测 64 KiB 边界，需足额容量。
	m := New(256<<10, 2, base.DefaultComparer)
	for _, op := range ops {
		if err := m.Prepare(Footprint(len(op.k), len(op.v))); err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		m.Add([]byte(op.k), op.seq, op.kind, []byte(op.v))
	}

	// seq=9：尚不可见。
	if _, found, _ := m.Get([]byte("a"), 9); found {
		t.Fatal("seq=9 should not see key a")
	}
	// seq=10：看到 v1。
	if v, found, del := m.Get([]byte("a"), 10); !found || del || string(v) != "v1" {
		t.Fatalf("seq=10 got (%q, %v, %v)", v, found, del)
	}
	// seq=12：看到墓碑。
	if _, found, del := m.Get([]byte("a"), 12); !found || !del {
		t.Fatalf("seq=12 expected tombstone, got found=%v del=%v", found, del)
	}
	// seq=15：看到 v2。
	if v, found, del := m.Get([]byte("a"), 15); !found || del || string(v) != "v2" {
		t.Fatalf("seq=15 got (%q, %v, %v)", v, found, del)
	}
	// 空键可读。
	if v, found, del := m.Get(nil, 15); !found || del || string(v) != "empty-key" {
		t.Fatalf("empty key got (%q, %v, %v)", v, found, del)
	}
}

func TestIteratorForwardBackwardAndSeek(t *testing.T) {
	m := New(64<<10, 2, base.DefaultComparer)
	entries := []struct {
		k   string
		seq uint64
		v   string
	}{
		{"b", 10, "b10"},
		{"a", 11, "a11"},
		{"c", 12, "c12"},
		{"b", 13, "b13"},
	}
	for _, e := range entries {
		_ = m.Prepare(Footprint(len(e.k), len(e.v)))
		m.Add([]byte(e.k), e.seq, keys.KindSet, []byte(e.v))
	}

	// 期望内部键顺序：a@11, b@13, b@10, c@12。
	wantVals := []string{"a11", "b13", "b10", "c12"}
	it := m.NewIter()
	defer it.Close()

	var fwd []string
	for ok := it.First(); ok; ok = it.Next() {
		fwd = append(fwd, string(it.Value()))
	}
	if fmt.Sprint(fwd) != fmt.Sprint(wantVals) {
		t.Fatalf("forward = %v, want %v", fwd, wantVals)
	}

	var bwd []string
	for ok := it.Last(); ok; ok = it.Prev() {
		bwd = append(bwd, string(it.Value()))
	}
	wantRev := []string{"c12", "b10", "b13", "a11"}
	if fmt.Sprint(bwd) != fmt.Sprint(wantRev) {
		t.Fatalf("backward = %v, want %v", bwd, wantRev)
	}

	// SeekGE / SeekLT 边界。
	if !it.SeekGE(keys.MakeSeekKey([]byte("b"), 12)) || string(it.Value()) != "b10" {
		t.Fatalf("SeekGE(b@12) = %q, want b10", it.Value())
	}
	if !it.SeekLT(keys.MakeSeekKey([]byte("b"), 12)) || string(it.Value()) != "b13" {
		t.Fatalf("SeekLT(b@12) = %q, want b13", it.Value())
	}
	if it.SeekLT(keys.MakeSeekKey([]byte("a"), keys.SeqMax)) {
		t.Fatal("SeekLT before first key should be invalid")
	}
}

// TestINV2RefsAndConcurrentReaders 验证双引用计数、状态转换与单写多读在 -race 下无竞争。
func TestINV2RefsAndConcurrentReaders(t *testing.T) {
	m := New(256<<10, 2, base.DefaultComparer)
	m.RefWriter()
	if m.ReadyForFlush() {
		t.Fatal("ReadyForFlush should be false while writerRef > 0")
	}
	m.UnrefWriter()
	if !m.ReadyForFlush() {
		t.Fatal("ReadyForFlush should be true after UnrefWriter")
	}

	// 单写者持续插入，4 个并发读者持续 Get 与迭代。
	const total = 400
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _, _ = m.Get([]byte("k0100"), keys.SeqMaxUser)
					it := m.NewIter()
					for ok := it.First(); ok; ok = it.Next() {
						_ = it.InternalKey()
						_ = it.Value()
					}
					it.Close()
				}
			}
		}()
	}

	for i := range total {
		k := fmt.Appendf(nil, "k%04d", i)
		v := fmt.Appendf(nil, "v%04d", i)
		if err := m.Prepare(Footprint(len(k), len(v))); err != nil {
			t.Fatalf("Prepare %d: %v", i, err)
		}
		m.Add(k, keys.SeqMin+uint64(i), keys.KindSet, v)
	}
	close(stop)
	wg.Wait()

	// 状态机：immutable → flushing → flushed → (readerRef==0) → freed。
	m.RefReader()
	m.SetState(StateImmutable)
	m.SetState(StateFlushing)
	m.SetState(StateFlushed)
	if m.State() != StateFlushed {
		t.Fatalf("state = %v, want StateFlushed while readerRef=1", m.State())
	}
	m.UnrefReader()
	if m.State() != StateFreed {
		t.Fatalf("state = %v, want StateFreed after last UnrefReader", m.State())
	}
}
