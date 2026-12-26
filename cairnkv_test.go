package cairnkv

import (
	"bytes"
	"errors"
	"testing"

	"github.com/LystranG/cairnkv/vfs"
)

func TestPublicAPIReadWriteBatchIterSnapshot(t *testing.T) {
	mem := vfs.NewMem()
	db, err := Open("/db", &Options{
		VFS:          mem,
		MemTableSize: 64 << 10,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	// 基础 Set / Get / Delete。
	if err := db.Set([]byte("b"), []byte("2"), nil); err != nil {
		t.Fatalf("Set b: %v", err)
	}
	if err := db.Set([]byte("a"), []byte("1"), nil); err != nil {
		t.Fatalf("Set a: %v", err)
	}
	snap, err := db.NewSnapshot()
	if err != nil {
		t.Fatalf("NewSnapshot: %v", err)
	}
	defer snap.Close()

	// 批量原子写覆盖 b、删除 a、新增 c 与 d。
	batch := db.NewBatch()
	batch.Set([]byte("b"), []byte("22"))
	batch.Delete([]byte("a"))
	batch.Set([]byte("c"), []byte("3"))
	batch.Set([]byte("d"), []byte("4"))
	if err := db.Apply(batch, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// 最新视图：a 不存在，b="22"。
	if _, err := db.Get([]byte("a")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(a) err = %v, want ErrNotFound", err)
	}
	if got, err := db.Get([]byte("b")); err != nil || string(got) != "22" {
		t.Fatalf("Get(b) = (%q, %v)", got, err)
	}

	// 快照视图：仍看到 a="1", b="2"，看不到 c。
	if got, err := snap.Get([]byte("a")); err != nil || string(got) != "1" {
		t.Fatalf("snap.Get(a) = (%q, %v)", got, err)
	}
	if _, err := snap.Get([]byte("c")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("snap.Get(c) err = %v, want ErrNotFound", err)
	}

	// 范围迭代器：[b, d) 应只产出 b 与 c，正反方向一致。
	it, err := db.NewIter(&IterOptions{LowerBound: []byte("b"), UpperBound: []byte("d")})
	if err != nil {
		t.Fatalf("NewIter: %v", err)
	}
	defer it.Close()

	var fwd []string
	for ok := it.First(); ok; ok = it.Next() {
		v, err := it.Value()
		if err != nil {
			t.Fatalf("Value: %v", err)
		}
		fwd = append(fwd, string(it.Key())+"="+string(v))
	}
	if len(fwd) != 2 || fwd[0] != "b=22" || fwd[1] != "c=3" {
		t.Fatalf("forward [b,d) = %v, want [b=22 c=3]", fwd)
	}

	var bwd []string
	for ok := it.Last(); ok; ok = it.Prev() {
		v, err := it.Value()
		if err != nil {
			t.Fatalf("Value: %v", err)
		}
		bwd = append(bwd, string(it.Key())+"="+string(v))
	}
	if len(bwd) != 2 || bwd[0] != "c=3" || bwd[1] != "b=22" {
		t.Fatalf("backward [b,d) = %v, want [c=3 b=22]", bwd)
	}

	// 方向切换：Next → Prev 与 Prev → Next。
	if !it.SeekGE([]byte("c")) || string(it.Key()) != "c" {
		t.Fatalf("SeekGE(c) failed")
	}
	if !it.Prev() || string(it.Key()) != "b" {
		t.Fatalf("Prev after SeekGE(c) = %q, want b", it.Key())
	}
	if !it.Next() || string(it.Key()) != "c" {
		t.Fatalf("Next after Prev = %q, want c", it.Key())
	}
}

type reverseComparer struct{}

func (reverseComparer) Compare(a, b []byte) int      { return bytes.Compare(b, a) }
func (reverseComparer) Name() string                 { return "test.reverse" }
func (reverseComparer) Separator(a, _ []byte) []byte { return a }
func (reverseComparer) Successor(a []byte) []byte    { return a }

func TestPublicAPICustomComparer(t *testing.T) {
	mem := vfs.NewMem()
	db, err := Open("/rev", &Options{
		VFS:          mem,
		Comparer:     reverseComparer{},
		MemTableSize: 64 << 10,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	for _, k := range []string{"a", "b", "c"} {
		if err := db.Set([]byte(k), []byte(k), nil); err != nil {
			t.Fatalf("Set %s: %v", k, err)
		}
	}
	it, err := db.NewIter(nil)
	if err != nil {
		t.Fatalf("NewIter: %v", err)
	}
	defer it.Close()

	var got []string
	for ok := it.First(); ok; ok = it.Next() {
		got = append(got, string(it.Key()))
	}
	if len(got) != 3 || got[0] != "c" || got[1] != "b" || got[2] != "a" {
		t.Fatalf("reverse comparer order = %v, want [c b a]", got)
	}
}
