// Package cairnkv 是一个嵌入式 LSM-Tree 键值引擎的公开入口，也是本模块唯一的稳定级 API。
//
// 职责：对外暴露 Open、*DB、Batch、Iterator、Snapshot、Options 与公开错误；具体实现都在 internal/ 下，
// 由本包装配（docs/cairnkv-design-overview-go.md §6、SC-65）。
//
// 规格的权威来源：
//   - 字节布局：docs/file-format.md
//   - 确认语义、协议与恢复：docs/durability.md
//   - 各项决定及其理由：docs/spec-closure.md
//
// 当前处于 M1（WAL 与崩溃恢复过渡实现，DU §13）：支持读写、批量原子写、快照、双向范围迭代、
// 组提交、毒化状态机与崩溃恢复。
package cairnkv

import "github.com/LystranG/cairnkv/internal/engine"

// DB 是 CairnKV 引擎句柄（SC-65）。所有公开方法均并发安全；
// 毒化后全部返回包装原始错误的 ErrEnginePoisoned，关闭后（含再次 Close）返回 ErrClosed。
type DB struct {
	inner *engine.DB
}

// Open 打开或初始化数据目录 dir 并返回引擎句柄（DU §13 T1–T6）。
// opts 为 nil 时使用全默认配置；参数非法返回包装 ErrInvalidOptions 的错误。
func Open(dir string, opts *Options) (*DB, error) {
	var o Options
	if opts != nil {
		o = *opts
	}
	o = o.withDefaults()
	if err := o.validate(); err != nil {
		return nil, err
	}
	inner, err := engine.Open(dir, engine.Config{
		Comparer:           o.Comparer,
		VFS:                o.VFS,
		SyncMode:           o.SyncMode,
		MemTableSize:       o.MemTableSize,
		MemTableCountLimit: o.Tuning.MemTableCountLimit,
		EventListener:      o.EventListener,
	})
	if err != nil {
		return nil, err
	}
	return &DB{inner: inner}, nil
}

// Get 点查 key 对应的最新可见值；键不存在时返回 ErrNotFound。
func (db *DB) Get(key []byte) ([]byte, error) {
	return db.inner.Get(key)
}

// Set 写入单个键值对；opts 为 nil 时继承 Options.SyncMode。
func (db *DB) Set(key, value []byte, opts *WriteOptions) error {
	return db.inner.Set(key, value, opts)
}

// Delete 写入单个删除墓碑；opts 为 nil 时继承 Options.SyncMode。
func (db *DB) Delete(key []byte, opts *WriteOptions) error {
	return db.inner.Delete(key, opts)
}

// Apply 原子应用整个批次；空批次直接返回 nil（DU §2.5、§3.1）。
func (db *DB) Apply(b *Batch, opts *WriteOptions) error {
	if b == nil {
		return db.inner.Apply(nil, opts)
	}
	return db.inner.Apply(b.inner, opts)
}

// NewBatch 创建一个新的空写批次。
func (db *DB) NewBatch() *Batch {
	return &Batch{inner: engine.NewBatch()}
}

// NewIter 返回范围扫描迭代器；opts 为 nil 时按当前可见视图扫描全库。
func (db *DB) NewIter(opts *IterOptions) (Iterator, error) {
	if opts == nil {
		return db.inner.NewIter(nil)
	}
	eo := &engine.IterOptions{
		LowerBound: opts.LowerBound,
		UpperBound: opts.UpperBound,
	}
	if opts.Snapshot != nil {
		eo.Snapshot = opts.Snapshot.inner
	}
	return db.inner.NewIter(eo)
}

// NewSnapshot 创建固定在当前可见序号上的只读快照（SC-31、SC-65）。
// 调用方用完必须调用 Snapshot.Close()。
func (db *DB) NewSnapshot() (*Snapshot, error) {
	s, err := db.inner.NewSnapshot()
	if err != nil {
		return nil, err
	}
	return &Snapshot{inner: s}, nil
}

// Flush 把当前非空活跃内存表与 WAL 轮换为不可变状态（M1 T6 仅做轮换，M2 起等待刷盘提交）。
func (db *DB) Flush() error {
	return db.inner.Flush()
}

// Metrics 返回当前可观测指标的只读快照（SC-65）。
func (db *DB) Metrics() Metrics {
	return db.inner.Metrics()
}

// Close 按 DU §10 C1–C6 关闭引擎。未毒化时 fsync 活跃 WAL 与目录；
// 已毒化时仅释放资源并返回 ErrEnginePoisoned；重复调用返回 ErrClosed。
func (db *DB) Close() error {
	return db.inner.Close()
}
