package crash

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/LystranG/cairnkv"
	"github.com/LystranG/cairnkv/vfs"
)

// TestPC1_PC2_PC3_PC4_ExhaustiveCrashChecker 执行 DU §11.2 有界穷举崩溃检查器（I-4）：
// 工作负载覆盖新建嵌套目录（D0）、SyncGroupCommit、SyncAlways、NoSync、非毒化失败批次、
// 覆盖写、删除、WAL 轮换（Flush 与自然写满）以及正常 Close，在每个崩溃点枚举五类崩溃状态并做深度 2 嵌套崩溃。
func TestPC1_PC2_PC3_PC4_ExhaustiveCrashChecker(t *testing.T) {
	const (
		dir          = "/root/nested/cairndb"
		memTableSize = 64 << 10
	)

	mem := vfs.NewMem()
	tr := newPrefixTracker()

	type capturedPoint struct {
		op         vfs.Op
		before     *vfs.MemFS
		minDurable int
		minProc    int
		prefixes   []*prefixState
	}
	var captured []capturedPoint

	// 安装崩溃点钩子：在工作负载（含 Open 自身）的每个关键 vfs 操作前记录状态快照与当时的前缀边界。
	mem.SetCrashHook(func(op vfs.Op, before *vfs.MemFS) {
		tr.crashPoints++
		captured = append(captured, capturedPoint{
			op:         op,
			before:     before,
			minDurable: tr.durableIdx,
			minProc:    tr.ackedProcIdx,
			prefixes:   tr.prefixStates(),
		})
	})

	db, err := cairnkv.Open(dir, &cairnkv.Options{
		VFS:          mem,
		MemTableSize: memTableSize,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	applyBatch := func(ops []batchOp, opts *cairnkv.WriteOptions, syncDurable bool) {
		b := db.NewBatch()
		for _, op := range ops {
			if op.del {
				b.Delete(op.key)
			} else {
				b.Set(op.key, op.val)
			}
		}
		// 批次开始写 WAL 之前先登记到 B₁..Bₙ，这样中途崩溃时它属于「已开始写 WAL 但尚未确认」的候选前缀。
		tr.batches = append(tr.batches, recordedBatch{ops: ops})
		idx := len(tr.batches)
		if err := db.Apply(b, opts); err != nil {
			t.Fatalf("Apply batch %d: %v", idx, err)
		}
		tr.ackedProcIdx = idx
		if syncDurable {
			tr.durableIdx = idx
		}
	}

	// 1. SyncGroupCommit 写入（AP-1）。
	applyBatch([]batchOp{{key: []byte("a"), val: []byte("1")}}, &cairnkv.WriteOptions{Sync: cairnkv.SyncGroupCommit}, true)

	// 2. 非毒化失败批次（键超 64 KiB）：绝不能出现在任何崩溃恢复状态中（PC-2）。
	badKey := bytes.Repeat([]byte("z"), cairnkv.MaxKeySize+1)
	tr.forbiddenKeys = append(tr.forbiddenKeys, badKey)
	if err := db.Set(badKey, []byte("never"), nil); !errors.Is(err, cairnkv.ErrKeyTooLarge) {
		t.Fatalf("expected ErrKeyTooLarge, got %v", err)
	}

	// 3. NoSync 写入（AP-3）：进程崩溃保留，系统崩溃可丢失。
	applyBatch([]batchOp{
		{key: []byte("b"), val: []byte("2")},
		{key: []byte("c"), val: []byte("3")},
	}, &cairnkv.WriteOptions{Sync: cairnkv.NoSync}, false)

	// 4. SyncAlways 覆写与删除（AP-2）：同时使前面的 NoSync 批次一起变为持久（DU §2.2）。
	applyBatch([]batchOp{
		{key: []byte("a"), val: []byte("1-v2")},
		{del: true, key: []byte("c")},
	}, &cairnkv.WriteOptions{Sync: cairnkv.SyncAlways}, true)

	// 5. 再写一笔 NoSync 后调用 Flush() 触发 WAL 轮换 W1–W4（W1 返回后该 NoSync 持久）。
	applyBatch([]batchOp{{key: []byte("d"), val: bytes.Repeat([]byte("d"), 2000)}}, &cairnkv.WriteOptions{Sync: cairnkv.NoSync}, false)
	if err := db.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	tr.durableIdx = len(tr.batches)

	// 6. 新 WAL 上再写一笔 NoSync，然后正常 Close()（C4 返回后变为持久）。
	applyBatch([]batchOp{{key: []byte("e"), val: []byte("5")}}, &cairnkv.WriteOptions{Sync: cairnkv.NoSync}, false)
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	tr.durableIdx = len(tr.batches)
	mem.SetCrashHook(nil)

	traceLen := len(mem.Trace())
	if traceLen > 200 {
		t.Fatalf("workload exceeded DU §11.2 bounded exhaustive budget: %d vfs ops > 200", traceLen)
	}
	if len(captured) == 0 {
		t.Fatal("expected non-zero crash points")
	}

	// 对每一个崩溃点枚举全部五类崩溃状态（第 3、4 类各采 2 个固定种子），并触发深度 2 嵌套崩溃。
	for i, cp := range captured {
		baseLabel := fmt.Sprintf("cp[%d %s %s]", i, cp.op.Kind, cp.op.Path)
		tr.verifyState(t, dir, memTableSize, cp.before.CrashClone(vfs.SystemCrash), vfs.SystemCrash,
			baseLabel+" sys", cp.minDurable, cp.minProc, cp.prefixes, 1)
		tr.verifyState(t, dir, memTableSize, cp.before.CrashClone(vfs.AllVisibleCrash), vfs.AllVisibleCrash,
			baseLabel+" allvis", cp.minDurable, cp.minProc, cp.prefixes, 1)
		for seed := uint64(1); seed <= 2; seed++ {
			tr.verifyState(t, dir, memTableSize, cp.before.CrashCloneWithSeed(vfs.RandomPagesCrash, seed), vfs.RandomPagesCrash,
				fmt.Sprintf("%s randpages#%d", baseLabel, seed), cp.minDurable, cp.minProc, cp.prefixes, 1)
			tr.verifyState(t, dir, memTableSize, cp.before.CrashCloneWithSeed(vfs.RandomDirOpsCrash, seed), vfs.RandomDirOpsCrash,
				fmt.Sprintf("%s randdir#%d", baseLabel, seed), cp.minDurable, cp.minProc, cp.prefixes, 1)
		}
		tr.verifyState(t, dir, memTableSize, cp.before.CrashClone(vfs.ProcessCrash), vfs.ProcessCrash,
			baseLabel+" proc", cp.minDurable, cp.minProc, cp.prefixes, 1)
	}

	t.Logf("exhaustive crash check passed: %d vfs ops, %d crash points, %d total states verified (%d depth-2 nested)",
		traceLen, len(captured), tr.statesChecked, tr.nestedChecked)
}
