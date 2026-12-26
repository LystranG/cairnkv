package engine

import (
	"fmt"

	"github.com/LystranG/cairnkv/internal/base"
)

// engineState 表示引擎的进程内生命周期状态：运行 → 毒化 → 已关闭（DU §9）。
type engineState uint32

const (
	stateRunning engineState = iota
	statePoisoned
	stateClosed
)

// poison 把引擎切换为进程内毒化状态（DU §9）。
//
// 不变量：
//   - INV-5：一旦发生同步失败或关键文件写失败，引擎永不再把未持久化写入报告为成功；
//   - E1：返回的错误同时包装 ErrEnginePoisoned 与原始错误，errors.Is 对两者均成立；
//   - E4：EventListener.Poisoned 最多触发一次；
//   - E3：取消后台 context，阻止后续后台任务启动。
//
// durability: define INV-5
func (db *DB) poison(cause error) error {
	var (
		errToReturn error
		notify      bool
	)
	db.queueMu.Lock()
	if db.poisonErr == nil {
		// durability: define E1
		db.poisonErr = fmt.Errorf("%w: %w", base.ErrEnginePoisoned, cause)
		if db.state.Load() == uint32(stateRunning) {
			db.state.Store(uint32(statePoisoned))
		}
		// durability: define E3
		if db.bgCancel != nil {
			db.bgCancel()
		}
		// 唤醒所有在停写中等待的写入者，让它们在 L3 重查毒化并退出。
		db.broadcastStallLocked()
		notify = true
	}
	errToReturn = db.poisonErr
	db.queueMu.Unlock()

	// durability: define E4
	if notify && db.cfg.EventListener.Poisoned != nil {
		db.cfg.EventListener.Poisoned(errToReturn)
	}
	return errToReturn
}

// poisonSync 在任何同步类调用（Sync / SyncData / SyncTo / 目录 Sync / OpenDir）失败时触发毒化（SC-48）。
// durability: define PS-1
func (db *DB) poisonSync(err error) error {
	return db.poison(err)
}

// poisonWALWrite 在 WAL 文件的 Create / Write / Close 失败时触发毒化（SC-36）。
// durability: define PS-2
func (db *DB) poisonWALWrite(err error) error {
	return db.poison(err)
}

// checkUsable 检查引擎是否处于可服务状态（E1 / C1）。读、快照、迭代器入口统一调用。
func (db *DB) checkUsable() error {
	switch engineState(db.state.Load()) {
	case stateRunning:
		return nil
	case stateClosed:
		return base.ErrClosed
	case statePoisoned:
		db.queueMu.Lock()
		err := db.poisonErr
		db.queueMu.Unlock()
		if err != nil {
			return err
		}
		return base.ErrEnginePoisoned
	default:
		return base.ErrClosed
	}
}

// handleReadError 处理读路径遇到的 I/O 或损坏错误：返回给调用者，不触发毒化（DU §9 PS-5）。
// durability: define PS-5
func (db *DB) handleReadError(err error) error {
	return err
}

func (db *DB) emitWarning(w WarningInfo) {
	if db.cfg.EventListener.Warning != nil {
		db.cfg.EventListener.Warning(w)
	}
}
