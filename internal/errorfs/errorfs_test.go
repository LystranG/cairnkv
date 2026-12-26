package errorfs

import (
	"errors"
	"testing"

	"github.com/LystranG/cairnkv/vfs"
)

func TestInjectorsAndPredicates(t *testing.T) {
	mem := vfs.NewMem()
	boom := errors.New("disk EIO")

	t.Run("When_PathMatch_OnIndex", func(t *testing.T) {
		fs := Wrap(mem, When(And(PathMatch("*.wal"), OpKindIn(OpSync)), OnIndex(1, boom)))
		f, err := fs.Create("/000002.wal")
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if _, err := f.Write([]byte("hello")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		// 第 0 次 Sync 成功，第 1 次失败，第 2 次恢复成功。
		if err := f.Sync(); err != nil {
			t.Fatalf("first Sync: %v", err)
		}
		if err := f.Sync(); !errors.Is(err, boom) {
			t.Fatalf("second Sync = %v, want %v", err, boom)
		}
		if err := f.Sync(); err != nil {
			t.Fatalf("third Sync: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})

	t.Run("Toggle_and_Syncs_predicate", func(t *testing.T) {
		tog := NewToggle(boom)
		fs := Wrap(mem, When(Syncs(), tog))
		if err := vfs.SyncDir(fs, "/"); err != nil {
			t.Fatalf("SyncDir before toggle: %v", err)
		}
		tog.On()
		if err := vfs.SyncDir(fs, "/"); !errors.Is(err, boom) {
			t.Fatalf("SyncDir after On = %v, want %v", err, boom)
		}
		tog.Off()
		if err := vfs.SyncDir(fs, "/"); err != nil {
			t.Fatalf("SyncDir after Off: %v", err)
		}
	})

	t.Run("AfterIndex_and_Any", func(t *testing.T) {
		fs := Wrap(mem, Any(
			When(OpKindIn(OpWrite), AfterIndex(1, boom)),
		))
		f, err := fs.Create("/a.txt")
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		defer f.Close()
		if _, err := f.Write([]byte("1")); err != nil {
			t.Fatalf("write 0: %v", err)
		}
		if _, err := f.Write([]byte("2")); !errors.Is(err, boom) {
			t.Fatalf("write 1 = %v, want %v", err, boom)
		}
		if _, err := f.Write([]byte("3")); !errors.Is(err, boom) {
			t.Fatalf("write 2 = %v, want %v", err, boom)
		}
	})

	t.Run("Randomly_deterministic", func(t *testing.T) {
		r1 := Randomly(0.5, 42, boom)
		r2 := Randomly(0.5, 42, boom)
		hits := 0
		for i := range 100 {
			e1 := r1.MaybeError(Op{Kind: OpWrite, Length: int64(i)})
			e2 := r2.MaybeError(Op{Kind: OpWrite, Length: int64(i)})
			if (e1 == nil) != (e2 == nil) {
				t.Fatalf("step %d not deterministic", i)
			}
			if e1 != nil {
				hits++
			}
		}
		if hits == 0 || hits == 100 {
			t.Fatalf("unexpected hit count %d/100", hits)
		}
	})
}
