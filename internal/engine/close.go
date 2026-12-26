package engine

import (
	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/vfs"
)

// Close 按 DU §10 C1–C6 关闭引擎。
// 正常关闭时把活跃 WAL 同步落盘（使已确认的 NoSync 写入变为持久），但不刷内存表；
// 已毒化时只释放文件与锁并返回 ErrEnginePoisoned（E5）；重复调用返回 ErrClosed。
func (db *DB) Close() error {
	// C1：持 queueMu 标记为已关闭；重复 Close 返回 ErrClosed；队列中尚未开始写 WAL 的写入者收到 ErrClosed。
	// durability: define C1
	db.queueMu.Lock()
	if engineState(db.state.Load()) == stateClosed {
		db.queueMu.Unlock()
		return base.ErrClosed
	}
	wasPoisoned := engineState(db.state.Load()) == statePoisoned
	db.state.Store(uint32(stateClosed))
	db.broadcastStallLocked()

	// 队列中尚未进入 inFlight 的写入者立即失败；若当前有 leader 处于 L5，它醒来会在 L3 看到 stateClosed。
	kept := db.queue[:0]
	for _, r := range db.queue {
		if r == db.leader {
			kept = append(kept, r)
			continue
		}
		completeLocked(r, base.ErrClosed)
	}
	db.queue = kept

	// C2：等待当前已进入写 WAL 阶段的组完成 L11。
	// durability: define C2
	waitCh := db.inFlightDone
	db.queueMu.Unlock()
	if waitCh != nil {
		<-waitCh
	}

	// C3：取消后台任务并等待所有后台协程退出（I-6）。
	// durability: define C3
	if db.bgCancel != nil {
		db.bgCancel()
	}
	db.bgWG.Wait()

	// 检查当前组完成过程中是否触发了毒化。
	db.queueMu.Lock()
	if db.poisonErr != nil {
		wasPoisoned = true
	}
	db.queueMu.Unlock()

	var retErr error
	if !wasPoisoned {
		// C4：未毒化时写出 WAL 缓冲并 fsync 活跃 WAL，使此前所有已确认写入（含 NoSync）持久（DU §2.2）。
		// durability: define C4
		if db.walWriter != nil {
			if err := db.walWriter.Sync(); err != nil {
				retErr = db.poisonSync(err)
				wasPoisoned = true
			}
		}
	}
	if !wasPoisoned {
		// C5：未毒化时做一次目录 fsync 兜底（D6）。
		// durability: define C5
		// durability: define D6
		if err := vfs.SyncDir(db.cfg.VFS, db.dir); err != nil {
			retErr = db.poisonSync(err)
			wasPoisoned = true
		}
	}

	// C6：关闭所有打开的文件、释放 readState 引用，最后释放 LOCK。
	// 既有迭代器与快照后续调用均因 stateClosed 返回 ErrClosed。
	// durability: define C6
	if db.walWriter != nil {
		if err := db.walWriter.Close(); err != nil && !wasPoisoned {
			retErr = db.poisonWALWrite(err)
			wasPoisoned = true
		}
		db.walWriter = nil
	}
	db.installReadStateLocked(nil)
	if db.lockCloser != nil {
		_ = db.lockCloser.Close()
		db.lockCloser = nil
	}

	// E5：若处于毒化状态，Close 返回包装原始错误的 ErrEnginePoisoned。
	// durability: define E5
	if wasPoisoned {
		db.queueMu.Lock()
		pErr := db.poisonErr
		db.queueMu.Unlock()
		if pErr != nil {
			return pErr
		}
		if retErr != nil {
			return retErr
		}
		return base.ErrEnginePoisoned
	}
	return nil
}
