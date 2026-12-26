package engine

import (
	"context"
	"io"
	"sync"
	"sync/atomic"

	"github.com/LystranG/cairnkv/internal/memtable"
	"github.com/LystranG/cairnkv/internal/metrics"
	"github.com/LystranG/cairnkv/internal/wal"
)

// DB 是 CairnKV 内部引擎实例，负责协调写入管线、内存表集合、WAL、毒化状态机、快照与恢复。
type DB struct {
	dir  string
	cfg  Config
	dbID [16]byte

	lockCloser io.Closer // 目录 LOCK 文件句柄，仅在 Close 或 Open 失败时释放

	// 引擎生命周期状态（running / poisoned / closed），读路径无锁快速判断。
	state atomic.Uint32

	// 序号水位（闭区间约定，DU §4.1）：
	//   - allocSeq 仅由提交管线 leader 与 Open 访问；
	//   - visibleSeq 原子发布，读路径与快照无锁读取。
	allocSeq       uint64
	visibleSeq     atomic.Uint64
	seqWarnEmitted bool

	// 文件号与活跃 WAL（仅由 leader 与 Open/Close 访问）。
	nextFileNum uint64
	walWriter   *wal.Writer

	// 内存表集合：versionMu 保护 active 与 immutables 的切换（W4）；
	// readStateMu 仅覆盖单指针 readState 的读取与替换（D02 §3.3）。
	versionMu   sync.Mutex
	activeMem   *memtable.MemTable
	immutables  []*memtable.MemTable // 最老在前，最新在后
	readStateMu sync.RWMutex
	readState   *readState

	// 快照登记表（SC-52）。
	snapMu     sync.Mutex
	nextSnapID uint64
	snapshots  map[uint64]*Snapshot

	// 提交管线队列、停写与毒化状态（全部由 queueMu 保护）。
	queueMu      sync.Mutex
	queue        []*writeReq
	leader       *writeReq     // 当前活跃的 leader（可能处于 L3–L11 任一阶段）
	inFlight     bool          // 当前组已进入 L6–L11（可能正在写 WAL）
	inFlightDone chan struct{} // inFlight 变为 false 时关闭
	poisonErr    error
	stalled      bool
	stallCh      chan struct{} // 停写解除、毒化或关闭时关闭并替换

	// 后台任务生命周期（遵守 I-6：只由 Open 创建，Close 取消并等待退出）。
	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup

	// 可观测指标（原子更新，支持无锁读取）。
	walTornTailBytes atomic.Int64
	writeStallCount  atomic.Int64
	writeStallNanos  atomic.Int64

	// 测试钩子（仅包内测试使用，生产为 nil）：
	//   - beforeSyncHook 在 L9 执行 walWriter.Sync 前调用，便于 synctest 精确定位并发窗口。
	beforeSyncHook func()
}

// Set 是单键写入的便捷封装（NewBatch + Apply）。
func (db *DB) Set(key, value []byte, o *WriteOptions) error {
	b := NewBatch()
	b.Set(key, value)
	return db.Apply(b, o)
}

// Delete 是单键删除的便捷封装（NewBatch + Apply）。
func (db *DB) Delete(key []byte, o *WriteOptions) error {
	b := NewBatch()
	b.Delete(key)
	return db.Apply(b, o)
}

// Metrics 返回当前可观测指标的快照（SC-65）。
func (db *DB) Metrics() metrics.Metrics {
	return metrics.Metrics{
		WALTornTailBytes: db.walTornTailBytes.Load(),
		WriteStallCount:  db.writeStallCount.Load(),
		WriteStallNanos:  db.writeStallNanos.Load(),
	}
}

// DBID 返回当前库的 16 字节身份标识（I-3）。
func (db *DB) DBID() [16]byte {
	return db.dbID
}

// VisibleSeq 返回当前已对读者可见的最大序号（DU §4.1）。
func (db *DB) VisibleSeq() uint64 {
	return db.visibleSeq.Load()
}

// setStalledForTest 供包内测试在 M1 阶段（T6 禁用 ST-1 时）驱动 L2/L5 停写状态机。
func (db *DB) setStalledForTest(on bool) {
	db.queueMu.Lock()
	defer db.queueMu.Unlock()
	if db.stalled == on {
		return
	}
	db.stalled = on
	if !on {
		db.broadcastStallLocked()
	}
}

// broadcastStallLocked 唤醒所有等待停写解除的协程，调用方持有 queueMu。
func (db *DB) broadcastStallLocked() {
	if db.stallCh != nil {
		close(db.stallCh)
		db.stallCh = make(chan struct{})
	}
}

// setAllocSeqForTest 供包内测试把序号推到边界附近以验证 ErrSequenceExhausted 与 0.9×2^56 告警。
func (db *DB) setAllocSeqForTest(seq uint64) {
	db.queueMu.Lock()
	defer db.queueMu.Unlock()
	db.allocSeq = seq
	db.visibleSeq.Store(seq)
}
