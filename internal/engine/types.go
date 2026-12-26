package engine

import (
	"time"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
	"github.com/LystranG/cairnkv/internal/memtable"
	"github.com/LystranG/cairnkv/internal/wal"
	"github.com/LystranG/cairnkv/vfs"
)

// MaxKeySize 是公开写入 API 允许的单键最大字节数（64 KiB，SC-09）。
const MaxKeySize = 64 << 10

// SyncMode 与根包 cairnkv.SyncMode 保持相同枚举取值（DU §2.1）。
type SyncMode uint8

const (
	SyncDefault     SyncMode = iota // 继承默认配置
	SyncGroupCommit                 // AP-1：共享组提交 fsync
	SyncAlways                      // AP-2：独占一组单独 fsync
	NoSync                          // AP-3：write() 进内核即确认
)

// StallMode 决定遭遇写停顿时的处理方式（SC-20、DU §3.3）。
type StallMode uint8

const (
	StallBlock       StallMode = iota // 零值默认：阻塞等待停写解除
	StallReturnError                  // 立即返回 ErrWriteStall（在写 WAL 之前判定）
)

// WriteOptions 控制单次写入的同步档位与停写行为（SC-20、SC-26）。
type WriteOptions struct {
	Sync    SyncMode
	OnStall StallMode
}

// IterOptions 控制范围扫描的半开边界 [LowerBound, UpperBound) 与快照（D03 §4.2）。
type IterOptions struct {
	LowerBound []byte
	UpperBound []byte
	Snapshot   *Snapshot
}

// CommitGroupInfo 描述一次组提交的观测事件（DU §3.4）。
type CommitGroupInfo struct {
	FirstSeq     uint64
	LastSeq      uint64
	Batches      int
	WALBytes     int
	Synced       bool
	SyncDuration time.Duration
	Err          error
}

// WarningInfo 描述引擎发出的非致命告警（SC-61、SC-65）。
type WarningInfo struct {
	Code    string // 稳定事件码，例如 "wal_torn_tail"、"sequence_near_exhaustion"
	Message string
	Path    string
	Err     error
}

// EventListener 接收引擎发出的结构化事件（DU §3.4、SC-61）。
// 回调在引擎关键路径上同步执行，必须很快返回，且不得调用 DB 的方法。
type EventListener struct {
	CommitGroup func(CommitGroupInfo)
	Poisoned    func(error)
	Warning     func(WarningInfo)
}

// Config 是打开内部引擎所需的完整配置（由根包 Options 校验并填入默认值后构造）。
type Config struct {
	Comparer           base.Comparer
	VFS                vfs.FS
	SyncMode           SyncMode
	MemTableSize       int
	MemTableCountLimit int
	EventListener      EventListener

	// TestDBID 仅用于确定性测试注入固定 dbID（I-3）；为 nil 时由 crypto/rand 随机生成。
	TestDBID *[16]byte
}

// Batch 是一组将按原子批次写入的变更操作（F-07、DU §2.5）。
type Batch struct {
	entries   []wal.Entry
	footprint int
	maxKeyLen int
}

// NewBatch 创建一个空批次。
func NewBatch() *Batch {
	return &Batch{}
}

// Set 向批次追加一次键值写入（会复制切片，调用方之后可自由复用入参）。
func (b *Batch) Set(key, value []byte) {
	k := append([]byte(nil), key...)
	v := append([]byte(nil), value...)
	b.entries = append(b.entries, wal.Entry{Kind: keys.KindSet, Key: k, Value: v})
	b.footprint += memtable.Footprint(len(k), len(v))
	if len(k) > b.maxKeyLen {
		b.maxKeyLen = len(k)
	}
}

// Delete 向批次追加一次删除墓碑。
func (b *Batch) Delete(key []byte) {
	k := append([]byte(nil), key...)
	b.entries = append(b.entries, wal.Entry{Kind: keys.KindDelete, Key: k})
	b.footprint += memtable.Footprint(len(k), 0)
	if len(k) > b.maxKeyLen {
		b.maxKeyLen = len(k)
	}
}

// Count 返回批次中的操作数。
func (b *Batch) Count() int {
	return len(b.entries)
}

// Footprint 返回批次的内存表占用估算（SC-53）。
func (b *Batch) Footprint() int {
	return b.footprint
}

// Reset 清空批次内容以便复用。
func (b *Batch) Reset() {
	b.entries = b.entries[:0]
	b.footprint = 0
	b.maxKeyLen = 0
}

// cloneEntries 返回批次条目的独立快照，避免调用方在 Apply 返回前并发修改 Batch。
func (b *Batch) cloneEntries() []wal.Entry {
	out := make([]wal.Entry, len(b.entries))
	for i, e := range b.entries {
		out[i] = wal.Entry{
			Kind:  e.Kind,
			Key:   append([]byte(nil), e.Key...),
			Value: append([]byte(nil), e.Value...),
		}
	}
	return out
}
