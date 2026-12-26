package engine

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/errorfs"
	"github.com/LystranG/cairnkv/internal/keys"
	"github.com/LystranG/cairnkv/internal/wal"
	"github.com/LystranG/cairnkv/vfs"
)

// TestT1ToT5_D0_D5_INV9_RecoveryAndSC64 覆盖 M1 过渡恢复协议 T1–T5、D0/D5、INV-9、V-08 与 SC-64。
func TestT1ToT5_D0_D5_INV9_RecoveryAndSC64(t *testing.T) {
	t.Run("T1_D0_D5_nested_dir_and_LOCK", func(t *testing.T) {
		mem := vfs.NewMem()
		db := openTestDB(t, mem, "/a/b/c/db", nil)
		// 同进程二次打开必须因 LOCK 互斥失败（T1 / SC-40）。
		if _, err := Open("/a/b/c/db", Config{VFS: mem, MemTableSize: 64 << 10, SyncMode: SyncGroupCommit}); err == nil {
			t.Fatal("T1 violated: second concurrent Open succeeded")
		}
		if err := db.Set([]byte("hello"), []byte("world"), nil); err != nil {
			t.Fatalf("Set: %v", err)
		}
		// 立即系统崩溃：D0 已同步所有新建祖先目录，D5 已同步 000002.wal 目录项，数据必须完整保留。
		crashed := mem.CrashClone(vfs.SystemCrash)
		db2 := openTestDB(t, crashed, "/a/b/c/db", nil)
		defer db2.Close()
		if got, err := db2.Get([]byte("hello")); err != nil || string(got) != "world" {
			t.Fatalf("after D0/D5 SystemCrash Get = (%q, %v)", got, err)
		}
		_ = db.Close()
	})

	t.Run("T2_ignores_unrelated_files_and_rejects_mismatched_dbID", func(t *testing.T) {
		mem := vfs.NewMem()
		db := openTestDB(t, mem, "/db", nil)
		if err := db.Set([]byte("k"), []byte("v"), nil); err != nil {
			t.Fatalf("Set: %v", err)
		}
		_ = db.Close()

		// 放入无关文件（如 .DS_Store），引擎不得报错或删除它（FF §6）。
		f, err := mem.Create("/db/.DS_Store")
		if err != nil {
			t.Fatalf("Create .DS_Store: %v", err)
		}
		_, _ = f.Write([]byte("junk"))
		_ = f.Close()

		db2 := openTestDB(t, mem, "/db", nil)
		if _, err := mem.Stat("/db/.DS_Store"); err != nil {
			t.Fatalf("unrelated file .DS_Store was removed: %v", err)
		}
		_ = db2.Close()

		// 混入另一个 dbID 的 WAL ⇒ ErrCorruption（T2 / I-3）。
		var otherID [16]byte
		otherID[0] = 0xEE
		wf, err := mem.Create("/db/000099.wal")
		if err != nil {
			t.Fatalf("Create foreign wal: %v", err)
		}
		w, err := wal.NewWriter(wf, 99, otherID)
		if err != nil {
			t.Fatalf("NewWriter: %v", err)
		}
		_ = w.Close()

		if _, err := Open("/db", Config{VFS: mem, MemTableSize: 64 << 10, SyncMode: SyncGroupCommit}); !errors.Is(err, base.ErrCorruption) {
			t.Fatalf("mismatched dbID err = %v, want ErrCorruption", err)
		}
	})

	t.Run("T3_INV9_sequence_gap_rejected_and_V08_monotonic", func(t *testing.T) {
		mem := vfs.NewMem()
		var dbID [16]byte
		dbID[0] = 0x42

		// 手工写一个断号 WAL：第一条 [10..10]，第二条 base=12（跳过 11）⇒ INV-9 报 ErrCorruption。
		_ = mem.MkdirAll("/gap", 0o755)
		wf, _ := mem.Create("/gap/000002.wal")
		w, _ := wal.NewWriter(wf, 2, dbID)
		r1, _ := wal.EncodeRecord(nil, 10, []wal.Entry{{Kind: keys.KindSet, Key: []byte("a"), Value: []byte("1")}})
		r2, _ := wal.EncodeRecord(nil, 12, []wal.Entry{{Kind: keys.KindSet, Key: []byte("b"), Value: []byte("2")}})
		_, _ = w.Append(r1)
		_, _ = w.Append(r2)
		_ = w.Sync()
		_ = w.Close()
		_ = vfs.SyncDir(mem, "/gap")

		if _, err := Open("/gap", Config{VFS: mem, MemTableSize: 64 << 10, SyncMode: SyncGroupCommit}); !errors.Is(err, base.ErrCorruption) {
			t.Fatalf("INV-9 sequence gap err = %v, want ErrCorruption", err)
		}

		// 正常恢复后，新写入序号必须严格大于已重放的最大序号（V-08）。
		db := openTestDB(t, mem, "/v08", nil)
		_ = db.Set([]byte("a"), []byte("1"), nil)
		_ = db.Set([]byte("b"), []byte("2"), nil)
		lastBefore := db.VisibleSeq()
		_ = db.Close()

		var newFirstSeq uint64
		db2 := openTestDB(t, mem, "/v08", func(cfg *Config) {
			cfg.EventListener = EventListener{
				CommitGroup: func(info CommitGroupInfo) {
					if newFirstSeq == 0 {
						newFirstSeq = info.FirstSeq
					}
				},
			}
		})
		defer db2.Close()
		if err := db2.Set([]byte("c"), []byte("3"), nil); err != nil {
			t.Fatalf("post-recovery Set: %v", err)
		}
		if newFirstSeq <= lastBefore {
			t.Fatalf("V-08 violated: post-recovery seq %d <= replayed max %d", newFirstSeq, lastBefore)
		}
	})

	t.Run("T4_torn_tail_truncate_and_SC64_X0_remove", func(t *testing.T) {
		mem := vfs.NewMem()
		db := openTestDB(t, mem, "/db", nil)
		_ = db.Set([]byte("k1"), []byte("v1"), nil)
		_ = db.Close()

		// 场景 A（X > 0）：在最后一个 WAL（000002.wal）末尾追加 25 字节垃圾模拟崩溃残尾。
		rw, err := mem.OpenReadWrite("/db/000002.wal")
		if err != nil {
			t.Fatalf("OpenReadWrite: %v", err)
		}
		info, _ := rw.Stat()
		cleanLen := info.Size()
		_, _ = rw.WriteAt(bytes.Repeat([]byte{0xDE}, 25), cleanLen)
		_ = rw.Sync()
		_ = rw.Close()

		var warned bool
		db2 := openTestDB(t, mem, "/db", func(cfg *Config) {
			cfg.EventListener = EventListener{
				Warning: func(w WarningInfo) {
					if w.Code == "wal_torn_tail" {
						warned = true
					}
				},
			}
		})
		if !warned || db2.Metrics().WALTornTailBytes != 25 {
			t.Fatalf("expected torn tail warning & 25 bytes, got warned=%v bytes=%d", warned, db2.Metrics().WALTornTailBytes)
		}
		// T4 必须已把 000002.wal 截断回 cleanLen，且重开无错。
		st, _ := mem.Stat("/db/000002.wal")
		if st.Size() != cleanLen {
			t.Fatalf("T4 did not truncate WAL: size=%d want=%d", st.Size(), cleanLen)
		}
		_ = db2.Close()

		// 场景 B（SC-64，X == 0）：目录里已有 000002.wal 与 000003.wal，再造一个 10 字节残头 000004.wal。
		f4, err := mem.Create("/db/000004.wal")
		if err != nil {
			t.Fatalf("Create 000004.wal: %v", err)
		}
		_, _ = f4.Write([]byte("CairnW")) // 截断的 6 字节文件头（X == 0）
		_ = f4.Sync()
		_ = f4.Close()
		_ = vfs.SyncDir(mem, "/db")

		db3 := openTestDB(t, mem, "/db", nil)
		// SC-64：000004.wal 必须已被删除，且 T5 分配的新 WAL 是 000005.wal（不复用 4）。
		if _, err := mem.Stat("/db/000004.wal"); err == nil {
			t.Fatal("SC-64 violated: header-torn 000004.wal was not removed")
		}
		if _, err := mem.Stat(filepath.Join("/db", wal.FormatFileName(5))); err != nil {
			t.Fatalf("T5 expected 000005.wal, got err=%v", err)
		}
		_ = db3.Close()

		// 二次重开必须成功（PC-3）。
		db4 := openTestDB(t, mem, "/db", nil)
		defer db4.Close()
		if got, err := db4.Get([]byte("k1")); err != nil || string(got) != "v1" {
			t.Fatalf("reopen after SC-64 cleanup Get(k1) = (%q, %v)", got, err)
		}
	})

	t.Run("Open_failure_releases_LOCK", func(t *testing.T) {
		mem := vfs.NewMem()
		boom := errors.New("create wal failed")
		tog := errorfs.NewToggle(boom)
		efs := errorfs.Wrap(mem, errorfs.When(errorfs.And(errorfs.PathMatch("*.wal"), errorfs.OpKindIn(errorfs.OpCreate)), tog))

		tog.On()
		if _, err := Open("/fail", Config{VFS: efs, MemTableSize: 64 << 10, SyncMode: SyncGroupCommit}); !errors.Is(err, boom) {
			t.Fatalf("expected boom error, got %v", err)
		}
		// 恢复后应能立即再次 Open，证明失败路径已释放 LOCK（DU §8.5）。
		tog.Off()
		db := openTestDB(t, efs, "/fail", nil)
		_ = db.Close()
	})
}
