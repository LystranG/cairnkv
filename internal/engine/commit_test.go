package engine

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
	"github.com/LystranG/cairnkv/internal/wal"
	"github.com/LystranG/cairnkv/vfs"
)

func openTestDB(t *testing.T, fsys vfs.FS, dir string, mutate func(*Config)) *DB {
	t.Helper()
	cfg := Config{
		Comparer:           base.DefaultComparer,
		VFS:                fsys,
		SyncMode:           SyncGroupCommit,
		MemTableSize:       64 << 10,
		MemTableCountLimit: 2,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	db, err := Open(dir, cfg)
	if err != nil {
		t.Fatalf("Open(%s): %v", dir, err)
	}
	return db
}

// TestL1ToL11_AP1_AP2_AP3_INV4_INV7_GroupCommitSynctest 用 testing/synctest 确定性验证组提交：
//   - AP-1：多个 SyncGroupCommit 并发写入合并成 1 次 fsync；
//   - AP-2：SyncAlways 始终独占一组；
//   - AP-3：NoSync 写出进内核后立即返回，进程崩溃保留、系统崩溃可能丢失，后续同步后转持久；
//   - INV-4：NoSync 组长不得吞并要求同步的等待者，反方向允许；
//   - INV-7：同步档批次在 fsync 完成前对读者不可见；
//   - L1–L11 与 CommitGroup 可观测事件。
func TestL1ToL11_AP1_AP2_AP3_INV4_INV7_GroupCommitSynctest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mem := vfs.NewMem()
		var (
			mu     sync.Mutex
			events []CommitGroupInfo
		)
		db := openTestDB(t, mem, "/db", func(cfg *Config) {
			cfg.EventListener = EventListener{
				CommitGroup: func(info CommitGroupInfo) {
					mu.Lock()
					events = append(events, info)
					mu.Unlock()
				},
			}
		})
		defer db.Close()

		// 1. 暂停第 1 组在 L9 fsync 之前，验证 INV-7（未 fsync 不可见），并让后续 3 个写入者排队合并成 1 组（AP-1）。
		entered := make(chan struct{})
		release := make(chan struct{})
		hookOnce := true
		db.beforeSyncHook = func() {
			if hookOnce {
				hookOnce = false
				close(entered)
				<-release
			}
		}

		errCh1 := make(chan error, 1)
		go func() {
			errCh1 <- db.Set([]byte("k0"), []byte("v0"), &WriteOptions{Sync: SyncGroupCommit})
		}()
		<-entered

		// INV-7：组 1 已写 WAL 但尚未完成 fsync，此时 Get 不可见。
		if _, err := db.Get([]byte("k0")); !errors.Is(err, base.ErrNotFound) {
			t.Fatalf("INV-7 violated: k0 visible before fsync: err=%v", err)
		}

		// 组 1 暂停在 L9 期间，依次入队 3 个 SyncGroupCommit + 1 个 NoSync（反向允许并入同步组）。
		errChs := make([]chan error, 4)
		for i := range 4 {
			errChs[i] = make(chan error, 1)
			mode := SyncGroupCommit
			if i == 3 {
				mode = NoSync
			}
			go func(idx int, m SyncMode) {
				errChs[idx] <- db.Set(fmt.Appendf(nil, "g%d", idx), []byte("val"), &WriteOptions{Sync: m})
			}(i, mode)
			synctest.Wait()
		}

		close(release)
		if err := <-errCh1; err != nil {
			t.Fatalf("leader 1 failed: %v", err)
		}
		for i, ch := range errChs {
			if err := <-ch; err != nil {
				t.Fatalf("follower %d failed: %v", i, err)
			}
		}

		mu.Lock()
		if len(events) != 2 {
			t.Fatalf("expected 2 commit groups (leader + merged 4), got %d: %+v", len(events), events)
		}
		if events[0].Batches != 1 || !events[0].Synced || events[0].FirstSeq != 10 || events[0].LastSeq != 10 {
			t.Fatalf("group 0 = %+v", events[0])
		}
		if events[1].Batches != 4 || !events[1].Synced || events[1].FirstSeq != 11 || events[1].LastSeq != 14 {
			t.Fatalf("group 1 = %+v, want Batches=4 Synced=true [11..14]", events[1])
		}
		events = nil
		mu.Unlock()

		// 2. 验证 AP-2（SyncAlways 独占一组）与 INV-4（NoSync 组长不得吞并 SyncGroupCommit）。
		entered2 := make(chan struct{})
		release2 := make(chan struct{})
		paused := true
		db.beforeSyncHook = func() {
			if paused {
				paused = false
				close(entered2)
				<-release2
			}
		}

		hold := make(chan error, 1)
		go func() { hold <- db.Set([]byte("hold"), []byte("1"), &WriteOptions{Sync: SyncGroupCommit}) }()
		<-entered2

		// 依次按序入队：NoSync -> SyncGroupCommit -> SyncAlways -> SyncGroupCommit。
		// 为确保入队顺序确定，每次入队后 synctest.Wait() 等前一个 goroutine 阻塞在队列上。
		order := []struct {
			key  string
			mode SyncMode
		}{
			{"ns1", NoSync},
			{"sg1", SyncGroupCommit},
			{"sa1", SyncAlways},
			{"sg2", SyncGroupCommit},
		}
		resCh := make([]chan error, len(order))
		for i, item := range order {
			resCh[i] = make(chan error, 1)
			go func(k string, m SyncMode, ch chan error) {
				ch <- db.Set([]byte(k), []byte("x"), &WriteOptions{Sync: m})
			}(item.key, item.mode, resCh[i])
			synctest.Wait()
		}

		close(release2)
		if err := <-hold; err != nil {
			t.Fatalf("hold failed: %v", err)
		}
		for i, ch := range resCh {
			if err := <-ch; err != nil {
				t.Fatalf("order[%d] failed: %v", i, err)
			}
		}

		mu.Lock()
		// 期望分组：
		//   [0] hold (1, Synced=true)
		//   [1] ns1  (1, Synced=false) —— INV-4 阻止它吸收 sg1
		//   [2] sg1  (1, Synced=true)  —— 遇到 SyncAlways sa1 截断
		//   [3] sa1  (1, Synced=true)  —— AP-2 独占一组
		//   [4] sg2  (1, Synced=true)
		if len(events) != 5 {
			t.Fatalf("expected 5 groups for INV-4/AP-2 isolation, got %d: %+v", len(events), events)
		}
		if events[1].Synced || events[1].Batches != 1 {
			t.Fatalf("INV-4 violated: NoSync group = %+v", events[1])
		}
		if !events[2].Synced || events[2].Batches != 1 || !events[3].Synced || events[3].Batches != 1 {
			t.Fatalf("AP-2 violated: events = %+v", events)
		}
		mu.Unlock()
	})
}

// TestAP3NoSyncDurabilityTransitions 验证 AP-3 与 DU §2.2：
// NoSync 进程崩溃保留、系统崩溃丢失；经后续同步写入/轮换/Close 后转为持久。
func TestAP3NoSyncDurabilityTransitions(t *testing.T) {
	mem := vfs.NewMem()
	db := openTestDB(t, mem, "/db", nil)
	if err := db.Set([]byte("ns"), []byte("1"), &WriteOptions{Sync: NoSync}); err != nil {
		t.Fatalf("Set NoSync: %v", err)
	}

	// 进程崩溃（第 5 类）保留已 write() 进内核的数据。
	procCrashed := mem.CrashClone(vfs.ProcessCrash)
	dbProc := openTestDB(t, procCrashed, "/db", nil)
	if got, err := dbProc.Get([]byte("ns")); err != nil || string(got) != "1" {
		t.Fatalf("after ProcessCrash Get(ns) = (%q, %v), want (\"1\", nil)", got, err)
	}
	_ = dbProc.Close()

	// 系统崩溃（第 1 类）丢失未 fsync 的 NoSync 写入。
	sysCrashed := mem.CrashClone(vfs.SystemCrash)
	dbSys := openTestDB(t, sysCrashed, "/db", nil)
	if _, err := dbSys.Get([]byte("ns")); !errors.Is(err, base.ErrNotFound) {
		t.Fatalf("after SystemCrash Get(ns) err = %v, want ErrNotFound", err)
	}
	_ = dbSys.Close()

	// 同 WAL 上后续一次 SyncGroupCommit 使前面的 NoSync 一并持久（DU §2.2 第 1 条）。
	if err := db.Set([]byte("sync"), []byte("2"), &WriteOptions{Sync: SyncGroupCommit}); err != nil {
		t.Fatalf("Set sync: %v", err)
	}
	sysCrashed2 := mem.CrashClone(vfs.SystemCrash)
	dbSys2 := openTestDB(t, sysCrashed2, "/db", nil)
	if got, err := dbSys2.Get([]byte("ns")); err != nil || string(got) != "1" {
		t.Fatalf("after subsequent sync Get(ns) = (%q, %v), want (\"1\", nil)", got, err)
	}
	_ = dbSys2.Close()
	_ = db.Close()
}

// TestL1_L7_INV8_ValidationAndSequenceExhausted 验证入口校验、空批次与序号耗尽均在写 WAL 之前判定（INV-8）。
func TestL1_L7_INV8_ValidationAndSequenceExhausted(t *testing.T) {
	mem := vfs.NewMem()
	var warnings []WarningInfo
	db := openTestDB(t, mem, "/db", func(cfg *Config) {
		cfg.MemTableSize = 64 << 10
		cfg.EventListener = EventListener{
			Warning: func(w WarningInfo) { warnings = append(warnings, w) },
		}
	})
	defer db.Close()

	startOff := db.walWriter.Offset()

	// 空批次直接返回 nil，不分配序号、不写 WAL（SC-30）。
	if err := db.Apply(NewBatch(), nil); err != nil {
		t.Fatalf("empty batch err = %v", err)
	}
	if db.VisibleSeq() != keys.SeqReservedMax || db.walWriter.Offset() != startOff {
		t.Fatalf("empty batch mutated seq=%d or wal offset=%d", db.VisibleSeq(), db.walWriter.Offset())
	}

	// 非法 WriteOptions ⇒ ErrInvalidOptions。
	if err := db.Set([]byte("a"), []byte("1"), &WriteOptions{Sync: SyncMode(99)}); !errors.Is(err, base.ErrInvalidOptions) {
		t.Fatalf("bad SyncMode err = %v, want ErrInvalidOptions", err)
	}
	if err := db.Set([]byte("a"), []byte("1"), &WriteOptions{OnStall: StallMode(99)}); !errors.Is(err, base.ErrInvalidOptions) {
		t.Fatalf("bad OnStall err = %v, want ErrInvalidOptions", err)
	}

	// 超过 64 KiB 的键 ⇒ ErrKeyTooLarge（SC-09）。
	bigKey := bytes.Repeat([]byte("k"), MaxKeySize+1)
	if err := db.Set(bigKey, []byte("v"), nil); !errors.Is(err, base.ErrKeyTooLarge) {
		t.Fatalf("oversize key err = %v, want ErrKeyTooLarge", err)
	}

	// footprint > MemTableSize / 2 ⇒ ErrBatchTooLarge（SC-53）。
	oversizeBatch := NewBatch()
	oversizeBatch.Set([]byte("k"), bytes.Repeat([]byte("v"), 32<<10)) // 1 + 32768 + 128 > 32768
	if err := db.Apply(oversizeBatch, nil); !errors.Is(err, base.ErrBatchTooLarge) {
		t.Fatalf("oversize batch err = %v, want ErrBatchTooLarge", err)
	}
	if db.walWriter.Offset() != startOff {
		t.Fatalf("INV-8 violated: rejected L1 writes wrote to WAL (off=%d > %d)", db.walWriter.Offset(), startOff)
	}

	// 序号跨越 0.9×2^56 触发一次 Warning（DU §4.5）。
	db.setAllocSeqForTest(keys.SeqWarnThreshold - 1)
	if err := db.Set([]byte("w1"), []byte("1"), nil); err != nil {
		t.Fatalf("Set near warn: %v", err)
	}
	if err := db.Set([]byte("w2"), []byte("2"), nil); err != nil {
		t.Fatalf("Set after warn: %v", err)
	}
	if len(warnings) != 1 || warnings[0].Code != "sequence_near_exhaustion" {
		t.Fatalf("expected 1 sequence warning, got %+v", warnings)
	}

	// 序号上限边界：剩 1 个序号时，2 条批次报 ErrSequenceExhausted 且不写 WAL（INV-8），1 条批次成功。
	db.setAllocSeqForTest(keys.SeqMaxUser - 1)
	offBefore := db.walWriter.Offset()
	b2 := NewBatch()
	b2.Set([]byte("x"), []byte("1"))
	b2.Set([]byte("y"), []byte("2"))
	if err := db.Apply(b2, nil); !errors.Is(err, base.ErrSequenceExhausted) {
		t.Fatalf("seq exhausted err = %v, want ErrSequenceExhausted", err)
	}
	if db.walWriter.Offset() != offBefore {
		t.Fatalf("INV-8 violated: ErrSequenceExhausted wrote to WAL")
	}
	if err := db.Set([]byte("last"), []byte("ok"), nil); err != nil {
		t.Fatalf("final legal sequence failed: %v", err)
	}
	if err := db.Set([]byte("over"), []byte("no"), nil); !errors.Is(err, base.ErrSequenceExhausted) {
		t.Fatalf("past max seq err = %v, want ErrSequenceExhausted", err)
	}
}

// TestL2_L5_WriteStallSynctest 用 testing/synctest 验证停写阻塞、StallReturnError、Close 与毒化唤醒。
func TestL2_L5_WriteStallSynctest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mem := vfs.NewMem()
		db := openTestDB(t, mem, "/db", nil)

		db.setStalledForTest(true)
		// L2：停写期间 StallReturnError 立即返回 ErrWriteStall。
		if err := db.Set([]byte("fast"), []byte("1"), &WriteOptions{OnStall: StallReturnError}); !errors.Is(err, base.ErrWriteStall) {
			t.Fatalf("L2 StallReturnError err = %v, want ErrWriteStall", err)
		}

		// L5：StallBlock 阻塞等待，直到停写解除。
		done := make(chan error, 1)
		go func() {
			done <- db.Set([]byte("wait"), []byte("1"), &WriteOptions{OnStall: StallBlock})
		}()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("StallBlock should stay blocked while stalled, got %v", err)
		default:
		}

		db.setStalledForTest(false)
		if err := <-done; err != nil {
			t.Fatalf("StallBlock after unstall failed: %v", err)
		}
		if db.Metrics().WriteStallCount < 1 {
			t.Fatalf("expected WriteStallCount >= 1, got %d", db.Metrics().WriteStallCount)
		}

		// 停写期间调用 Close，等待中的写入者收到 ErrClosed。
		db.setStalledForTest(true)
		done2 := make(chan error, 1)
		go func() {
			done2 <- db.Set([]byte("wait2"), []byte("2"), &WriteOptions{OnStall: StallBlock})
		}()
		synctest.Wait()
		if err := db.Close(); err != nil {
			t.Fatalf("Close during stall: %v", err)
		}
		if err := <-done2; !errors.Is(err, base.ErrClosed) {
			t.Fatalf("stalled writer on Close got %v, want ErrClosed", err)
		}
	})
}

// TestW1_W2_W3_W4_INV6_T6_RotationAndFlush 验证内存表满自动轮换、Flush 轮换与旧 WAL 同步（INV-6）。
func TestW1_W2_W3_W4_INV6_T6_RotationAndFlush(t *testing.T) {
	mem := vfs.NewMem()
	db := openTestDB(t, mem, "/db", func(cfg *Config) {
		cfg.MemTableSize = 64 << 10
	})

	// 写入超过 64 KiB 触发至少 2 次 W1–W4 轮换，先用 NoSync 写入以验证 W1 负责同步旧 WAL（INV-6）。
	payload := bytes.Repeat([]byte("a"), 8000)
	for i := range 12 {
		k := fmt.Appendf(nil, "k%02d", i)
		if err := db.Set(k, payload, &WriteOptions{Sync: NoSync}); err != nil {
			t.Fatalf("Set %d: %v", i, err)
		}
	}
	// 显式 Flush 强制把当前非空表也轮换并同步旧 WAL（DU §2.2 第 2 条、T6）。
	if err := db.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	// 空活跃表再次 Flush 不产生多余 WAL。
	walCountBefore, _ := mem.List("/db")
	if err := db.Flush(); err != nil {
		t.Fatalf("second Flush on empty memtable: %v", err)
	}
	walCountAfter, _ := mem.List("/db")
	if len(walCountBefore) != len(walCountAfter) {
		t.Fatalf("Flush on empty memtable created extra WAL: %v -> %v", walCountBefore, walCountAfter)
	}

	// 验证所有旧 WAL 均保留（T6 不删 WAL），且系统崩溃后所有已轮换写入全部可读（INV-6）。
	var walNums []uint64
	for _, name := range walCountAfter {
		if n, ok := wal.ParseFileName(name); ok {
			walNums = append(walNums, n)
		}
	}
	if len(walNums) < 3 {
		t.Fatalf("expected >= 3 WAL files after rotations, got %v", walCountAfter)
	}

	crashed := mem.CrashClone(vfs.SystemCrash)
	db2 := openTestDB(t, crashed, "/db", nil)
	defer db2.Close()
	for i := range 12 {
		k := fmt.Appendf(nil, "k%02d", i)
		got, err := db2.Get(k)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("after rotation SystemCrash Get(%s): err=%v len=%d", k, err, len(got))
		}
	}
	_ = db.Close()
}
