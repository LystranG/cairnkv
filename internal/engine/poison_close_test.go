package engine

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/errorfs"
	"github.com/LystranG/cairnkv/vfs"
)

// TestINV5_PS1_PS2_PS5_E1ToE6_PoisoningAndReopen 验证毒化触发条件（PS-1/2）、不触发（PS-5）与全部效果（E1–E6）。
func TestINV5_PS1_PS2_PS5_E1ToE6_PoisoningAndReopen(t *testing.T) {
	t.Run("PS1_sync_failure_triggers_E1_to_E6", func(t *testing.T) {
		mem := vfs.NewMem()
		boom := errors.New("simulated EIO on fsync")
		tog := errorfs.NewToggle(boom)
		efs := errorfs.Wrap(mem, errorfs.When(errorfs.And(errorfs.PathMatch("*.wal"), errorfs.OpKindIn(errorfs.OpSync)), tog))

		var poisonCalls atomic.Int32
		db := openTestDB(t, efs, "/db", func(cfg *Config) {
			cfg.EventListener = EventListener{
				Poisoned: func(err error) {
					poisonCalls.Add(1)
				},
			}
		})

		// 先成功写入一条基线数据并持有快照与迭代器。
		if err := db.Set([]byte("k1"), []byte("v1"), nil); err != nil {
			t.Fatalf("baseline Set: %v", err)
		}
		snap, err := db.NewSnapshot()
		if err != nil {
			t.Fatalf("NewSnapshot: %v", err)
		}
		defer snap.Close()
		iter, err := db.NewIter(nil)
		if err != nil {
			t.Fatalf("NewIter: %v", err)
		}
		defer iter.Close()

		// 打开故障注入：触发 PS-1（WAL Sync 失败）。
		tog.On()
		err = db.Set([]byte("k2"), []byte("v2"), &WriteOptions{Sync: SyncGroupCommit})
		if !errors.Is(err, base.ErrEnginePoisoned) || !errors.Is(err, boom) {
			t.Fatalf("PS-1 write err = %v, want wraps ErrEnginePoisoned & boom", err)
		}

		// E1：后续所有 API（读、写、快照、迭代器）均返回包装原始错误的 ErrEnginePoisoned。
		if _, err := db.Get([]byte("k1")); !errors.Is(err, base.ErrEnginePoisoned) || !errors.Is(err, boom) {
			t.Fatalf("E1 Get err = %v", err)
		}
		if err := db.Set([]byte("k3"), []byte("v3"), nil); !errors.Is(err, base.ErrEnginePoisoned) {
			t.Fatalf("E1 Set err = %v", err)
		}
		if _, err := db.NewSnapshot(); !errors.Is(err, base.ErrEnginePoisoned) {
			t.Fatalf("E1 NewSnapshot err = %v", err)
		}
		if _, err := db.NewIter(nil); !errors.Is(err, base.ErrEnginePoisoned) {
			t.Fatalf("E1 NewIter err = %v", err)
		}
		if _, err := snap.Get([]byte("k1")); !errors.Is(err, base.ErrEnginePoisoned) {
			t.Fatalf("E1 existing Snapshot.Get err = %v", err)
		}
		if iter.First() || !errors.Is(iter.Error(), base.ErrEnginePoisoned) {
			t.Fatalf("E1 existing Iterator.First valid=%v err=%v", iter.Valid(), iter.Error())
		}

		// E4：Poisoned 事件只触发一次。
		if got := poisonCalls.Load(); got != 1 {
			t.Fatalf("E4 Poisoned callback count = %d, want 1", got)
		}

		// E5：Close 不再调用 WAL Sync，只关闭文件并释放锁，返回 ErrEnginePoisoned。
		syncCountBeforeClose := countOps(mem.Trace(), vfs.OpSync)
		closeErr := db.Close()
		if !errors.Is(closeErr, base.ErrEnginePoisoned) || !errors.Is(closeErr, boom) {
			t.Fatalf("E5 Close err = %v, want ErrEnginePoisoned", closeErr)
		}
		if countOps(mem.Trace(), vfs.OpSync) != syncCountBeforeClose {
			t.Fatalf("E5 violated: Close performed extra WAL Sync on poisoned DB")
		}

		// E6：同一进程在 Close 之后可正常重开（恢复到基线一致状态）。
		tog.Off()
		db2 := openTestDB(t, efs, "/db", nil)
		defer db2.Close()
		if got, err := db2.Get([]byte("k1")); err != nil || string(got) != "v1" {
			t.Fatalf("E6 reopen Get(k1) = (%q, %v), want (\"v1\", nil)", got, err)
		}
	})

	t.Run("PS1_OpenDir_failure_on_rotation_poisons", func(t *testing.T) {
		mem := vfs.NewMem()
		boom := errors.New("dir sync EIO")
		tog := errorfs.NewToggle(boom)
		efs := errorfs.Wrap(mem, errorfs.When(errorfs.OpKindIn(errorfs.OpOpenDir), tog))

		db := openTestDB(t, efs, "/db", nil)
		if err := db.Set([]byte("a"), []byte("1"), nil); err != nil {
			t.Fatalf("Set: %v", err)
		}
		tog.On()
		if err := db.Flush(); !errors.Is(err, base.ErrEnginePoisoned) || !errors.Is(err, boom) {
			t.Fatalf("OpenDir failure on Flush err = %v, want ErrEnginePoisoned", err)
		}
		_ = db.Close()
	})

	t.Run("PS2_WAL_Write_failure_poisons", func(t *testing.T) {
		mem := vfs.NewMem()
		boom := errors.New("ENOSPC on WAL write")
		tog := errorfs.NewToggle(boom)
		efs := errorfs.Wrap(mem, errorfs.When(errorfs.And(errorfs.PathMatch("*.wal"), errorfs.OpKindIn(errorfs.OpWrite)), tog))

		db := openTestDB(t, efs, "/db", nil)
		tog.On()
		if err := db.Set([]byte("a"), []byte("1"), &WriteOptions{Sync: NoSync}); !errors.Is(err, base.ErrEnginePoisoned) || !errors.Is(err, boom) {
			t.Fatalf("PS-2 write err = %v, want ErrEnginePoisoned", err)
		}
		_ = db.Close()
	})

	t.Run("PS5_read_error_does_not_poison", func(t *testing.T) {
		mem := vfs.NewMem()
		db := openTestDB(t, mem, "/db", nil)
		defer db.Close()
		readErr := db.handleReadError(base.ErrCorruption)
		if !errors.Is(readErr, base.ErrCorruption) {
			t.Fatalf("PS-5 returned %v", readErr)
		}
		if err := db.Set([]byte("ok"), []byte("still-running"), nil); err != nil {
			t.Fatalf("PS-5 unexpectedly poisoned DB: %v", err)
		}
	})
}

// TestC1ToC6_D6_CloseProtocol 验证正常关闭流程 C1–C6 与 D6 目录兜底同步。
func TestC1ToC6_D6_CloseProtocol(t *testing.T) {
	mem := vfs.NewMem()
	db := openTestDB(t, mem, "/db", nil)

	// 写入 NoSync 数据并持有快照与迭代器。
	if err := db.Set([]byte("ns"), []byte("persisted-on-close"), &WriteOptions{Sync: NoSync}); err != nil {
		t.Fatalf("Set NoSync: %v", err)
	}
	snap, err := db.NewSnapshot()
	if err != nil {
		t.Fatalf("NewSnapshot: %v", err)
	}
	iter, err := db.NewIter(nil)
	if err != nil {
		t.Fatalf("NewIter: %v", err)
	}

	syncDirBefore := countOps(mem.Trace(), vfs.OpSyncDir)
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// C5 / D6：正常 Close 应做目录 fsync 兜底。
	if countOps(mem.Trace(), vfs.OpSyncDir) <= syncDirBefore {
		t.Fatal("C5/D6 violated: Close did not SyncDir")
	}
	// C1：重复 Close 返回 ErrClosed。
	if err := db.Close(); !errors.Is(err, base.ErrClosed) {
		t.Fatalf("C1 second Close err = %v, want ErrClosed", err)
	}
	// C6：既有快照与迭代器后续调用返回 ErrClosed。
	if _, err := snap.Get([]byte("ns")); !errors.Is(err, base.ErrClosed) {
		t.Fatalf("C6 closed DB Snapshot.Get err = %v, want ErrClosed", err)
	}
	if iter.First() || !errors.Is(iter.Error(), base.ErrClosed) {
		t.Fatalf("C6 closed DB Iterator err = %v, want ErrClosed", iter.Error())
	}
	_ = iter.Close()
	_ = snap.Close()

	// C4：正常 Close 之后系统崩溃，先前 NoSync 的写入已持久可读；C6 锁已释放可重开。
	crashed := mem.CrashClone(vfs.SystemCrash)
	db2 := openTestDB(t, crashed, "/db", nil)
	defer db2.Close()
	if got, err := db2.Get([]byte("ns")); err != nil || string(got) != "persisted-on-close" {
		t.Fatalf("C4 after Close+SystemCrash Get(ns) = (%q, %v)", got, err)
	}
}

func countOps(trace []vfs.Op, kind vfs.OpKind) int {
	n := 0
	for _, op := range trace {
		if op.Kind == kind {
			n++
		}
	}
	return n
}
