package crash

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/LystranG/cairnkv"
	"github.com/LystranG/cairnkv/internal/errorfs"
	"github.com/LystranG/cairnkv/vfs"
)

// TestFaultInjectionAndLargeWorkloadRandomCrash 验证两类故障场景：
//  1. vfs 层定点注入 WAL Write / Sync / Create / OpenDir 失败后毒化并重开仍满足前缀一致性（PC-1、PC-3）；
//  2. 较大工作负载（超过 200 次 vfs 操作、多次 WAL 轮换）下随机 CrashClone 均满足前缀一致性（DU §11.2）。
func TestFaultInjectionAndLargeWorkloadRandomCrash(t *testing.T) {
	t.Run("errorfs_WAL_sync_and_write_faults_preserve_prefix", func(t *testing.T) {
		faultPreds := []struct {
			name string
			pred errorfs.Predicate
		}{
			{"WAL_Sync", errorfs.And(errorfs.PathMatch("*.wal"), errorfs.OpKindIn(errorfs.OpSync))},
			{"WAL_Write", errorfs.And(errorfs.PathMatch("*.wal"), errorfs.OpKindIn(errorfs.OpWrite))},
			{"WAL_Create_on_rotate", errorfs.And(errorfs.PathMatch("*.wal"), errorfs.OpKindIn(errorfs.OpCreate))},
			{"OpenDir_on_rotate", errorfs.OpKindIn(errorfs.OpOpenDir)},
		}

		for _, tc := range faultPreds {
			t.Run(tc.name, func(t *testing.T) {
				mem := vfs.NewMem()
				boom := errors.New("injected " + tc.name)
				tog := errorfs.NewToggle(boom)
				efs := errorfs.Wrap(mem, errorfs.When(tc.pred, tog))

				tr := newPrefixTracker()
				db, err := cairnkv.Open("/fdb", &cairnkv.Options{
					VFS:          efs,
					MemTableSize: 64 << 10,
				})
				if err != nil {
					t.Fatalf("Open: %v", err)
				}

				// 先同步提交 3 个批次建立已持久基线 K=3。
				for i := range 3 {
					k := fmt.Appendf(nil, "base-%d", i)
					v := fmt.Appendf(nil, "val-%d", i)
					tr.batches = append(tr.batches, recordedBatch{ops: []batchOp{{key: k, val: v}}})
					if err := db.Set(k, v, &cairnkv.WriteOptions{Sync: cairnkv.SyncGroupCommit}); err != nil {
						t.Fatalf("baseline Set %d: %v", i, err)
					}
					tr.durableIdx = len(tr.batches)
					tr.ackedProcIdx = len(tr.batches)
				}

				// 打开故障注入并触发相应路径（Create/OpenDir 通过 Flush 轮换触发）。
				tog.On()
				if tc.name == "WAL_Create_on_rotate" || tc.name == "OpenDir_on_rotate" {
					err = db.Flush()
				} else {
					tr.batches = append(tr.batches, recordedBatch{ops: []batchOp{{key: []byte("inflight"), val: []byte("maybe")}}})
					err = db.Set([]byte("inflight"), []byte("maybe"), &cairnkv.WriteOptions{Sync: cairnkv.SyncGroupCommit})
				}
				if !errors.Is(err, cairnkv.ErrEnginePoisoned) {
					t.Fatalf("expected ErrEnginePoisoned on %s, got %v", tc.name, err)
				}
				if cerr := db.Close(); !errors.Is(cerr, cairnkv.ErrEnginePoisoned) {
					t.Fatalf("Close poisoned DB err = %v, want ErrEnginePoisoned", cerr)
				}

				// 故障解除后，在多种崩溃状态下重开均须成功且命中合法前缀 [K, n]。
				prefixes := tr.prefixStates()
				for _, mode := range []vfs.CrashMode{
					vfs.SystemCrash,
					vfs.AllVisibleCrash,
					vfs.RandomPagesCrash,
					vfs.RandomDirOpsCrash,
					vfs.ProcessCrash,
				} {
					crashed := mem.CrashCloneWithSeed(mode, 77)
					// 毒化运行排除 PC-4（DU §11.1 / SC-58），按系统崩溃下界校验 PC-1..PC-3。
					tr.verifyState(t, "/fdb", 64<<10, crashed, vfs.SystemCrash,
						fmt.Sprintf("%s mode=%d", tc.name, mode), tr.durableIdx, 0, prefixes, 2)
				}
			})
		}
	})

	t.Run("large_workload_random_CrashClone", func(t *testing.T) {
		mem := vfs.NewMem()
		tr := newPrefixTracker()
		db, err := cairnkv.Open("/large", &cairnkv.Options{
			VFS:          mem,
			MemTableSize: 64 << 10,
		})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}

		rng := rand.New(rand.NewPCG(2026, 1225))
		modes := []cairnkv.SyncMode{cairnkv.SyncGroupCommit, cairnkv.SyncAlways, cairnkv.NoSync}
		valBuf := bytes.Repeat([]byte("x"), 2048)

		for i := range 80 {
			mode := modes[rng.IntN(len(modes))]
			k := fmt.Appendf(nil, "k%03d", rng.IntN(32))
			var op batchOp
			if i%5 == 0 {
				op = batchOp{del: true, key: k}
			} else {
				op = batchOp{key: k, val: append(fmt.Appendf(nil, "%d-", i), valBuf[:rng.IntN(len(valBuf))]...)}
			}
			tr.batches = append(tr.batches, recordedBatch{ops: []batchOp{op}})
			if op.del {
				err = db.Delete(op.key, &cairnkv.WriteOptions{Sync: mode})
			} else {
				err = db.Set(op.key, op.val, &cairnkv.WriteOptions{Sync: mode})
			}
			if err != nil {
				t.Fatalf("step %d write: %v", i, err)
			}
			tr.ackedProcIdx = len(tr.batches)
			if mode != cairnkv.NoSync {
				tr.durableIdx = len(tr.batches)
			}
			// 每 20 步拍一次随机崩溃快照校验。
			if i%20 == 19 {
				prefixes := tr.prefixStates()
				for seed := uint64(1); seed <= 3; seed++ {
					tr.verifyState(t, "/large", 64<<10, mem.CrashCloneWithSeed(vfs.RandomPagesCrash, seed+uint64(i)),
						vfs.RandomPagesCrash, fmt.Sprintf("large step=%d rp#%d", i, seed),
						tr.durableIdx, tr.ackedProcIdx, prefixes, 2)
					tr.verifyState(t, "/large", 64<<10, mem.CrashCloneWithSeed(vfs.RandomDirOpsCrash, seed+uint64(i)),
						vfs.RandomDirOpsCrash, fmt.Sprintf("large step=%d rd#%d", i, seed),
						tr.durableIdx, tr.ackedProcIdx, prefixes, 2)
				}
				tr.verifyState(t, "/large", 64<<10, mem.CrashClone(vfs.ProcessCrash),
					vfs.ProcessCrash, fmt.Sprintf("large step=%d proc", i),
					tr.durableIdx, tr.ackedProcIdx, prefixes, 2)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})
}
