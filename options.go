package cairnkv

import (
	"fmt"

	"github.com/LystranG/cairnkv/internal/engine"
	"github.com/LystranG/cairnkv/internal/metrics"
	"github.com/LystranG/cairnkv/vfs"
)

// MaxKeySize 是公开写入 API 允许的单键最大字节数（64 KiB，SC-09）。
const MaxKeySize = engine.MaxKeySize

// SyncMode 决定一次写入在确认前需要达到的持久性（docs/durability.md §2.1）。
type SyncMode = engine.SyncMode

const (
	// SyncDefault 是零值。在 Options 中等同 SyncGroupCommit；在 WriteOptions 中表示继承 Options.SyncMode。
	SyncDefault = engine.SyncDefault
	// SyncGroupCommit 是默认档：与同组其他写入共享一次 fsync，fsync 成功后才确认（AP-1）。
	SyncGroupCommit = engine.SyncGroupCommit
	// SyncAlways：每个批次独占一组、单独一次 fsync（AP-2）。持久性与 SyncGroupCommit 相同，用作对照实验的基线。
	SyncAlways = engine.SyncAlways
	// NoSync：批次的 WAL 字节写进内核就确认，不等 fsync（AP-3）。进程崩溃不丢，系统崩溃可能丢，须显式选择。
	NoSync = engine.NoSync
)

// StallMode 决定写入遇到停写时的处理方式（SC-20、DU §3.3）。
type StallMode = engine.StallMode

const (
	// StallBlock 是零值默认：阻塞等待直到停写解除、关闭或毒化。
	StallBlock = engine.StallBlock
	// StallReturnError：处于停写状态时在写 WAL 之前立即返回 ErrWriteStall。
	StallReturnError = engine.StallReturnError
)

// WriteOptions 控制单次 Set / Delete / Apply 的同步档位与停写行为（SC-20、SC-26）。
type WriteOptions = engine.WriteOptions

// CommitGroupInfo 描述一次组提交的可观测事件（DU §3.4）。
type CommitGroupInfo = engine.CommitGroupInfo

// WarningInfo 描述引擎发出的非致命告警（SC-61、SC-65）。
type WarningInfo = engine.WarningInfo

// EventListener 接收引擎发出的结构化事件（DU §3.4、SC-61）。
// 回调在引擎关键路径上同步调用，必须很快返回，且不得调用 DB 的方法。
type EventListener = engine.EventListener

// Metrics 是引擎可观测指标的只读快照（SC-65）。
type Metrics = metrics.Metrics

// 默认值与取值范围（SC-53，DU §2.5）。
const (
	defaultMemTableSize       = 4 << 20  // 4 MiB
	minMemTableSize           = 64 << 10 // 64 KiB
	maxMemTableSize           = 1 << 30  // 1 GiB
	defaultMemTableCountLimit = 2
)

// Options 是 Open 的配置。任何字段的零值都表示「使用默认值」。
//
// 本结构的字段是稳定级：改变它们会改变持久化语义或资源上限。只影响策略的实验级参数放在 Tuning 里。
// 字段注释中的「对应」一行给出它在 Pebble / Badger / LevelDB 中的名字，方便对照阅读源码。
type Options struct {
	// Comparer 定义用户键的顺序。nil ⇒ DefaultComparer。
	// 库建好之后不能更换：重开时名字不一致 ⇒ ErrInvalidOptions（DU R5）。
	// 对应：Pebble Options.Comparer；Badger 无（固定字节序）；LevelDB Options::comparator。
	Comparer Comparer

	// VFS 是引擎使用的文件系统。nil ⇒ vfs.Default()（操作系统文件系统）。
	// 测试中注入 vfs.NewMem() 即可构造崩溃后的状态。
	// 对应：Pebble Options.FS；Badger 无；LevelDB Options::env。
	VFS vfs.FS

	// SyncMode 是写入的默认同步档位，单次写入可以用 WriteOptions 覆盖（DU §2.1）。
	// SyncDefault ⇒ SyncGroupCommit。
	// 对应：Pebble WriteOptions.Sync；Badger Options.SyncWrites；LevelDB WriteOptions::sync。
	SyncMode SyncMode

	// MemTableSize 是单个内存表的容量（字节）。0 ⇒ 4 MiB；必须在 [64 KiB, 1 GiB] 内（SC-53）。
	// 单个批次的内存表占用估算不得超过它的一半，否则 ErrBatchTooLarge（SC-09）。
	// 对应：Pebble Options.MemTableSize；Badger Options.MemTableSize；LevelDB Options::write_buffer_size。
	MemTableSize int

	// EventListener 接收组提交、毒化与告警事件（DU §3.4、SC-61）。字段为 nil 时忽略对应事件。
	// 对应：Pebble Options.EventListener；Badger 无；LevelDB 无（用 Logger）。
	EventListener EventListener

	// Tuning 是实验级参数。
	Tuning TuningOptions
}

// TuningOptions 是实验级参数：只影响策略与资源，不改变磁盘字节和持久化语义；
// 名字和默认值可能随实验调整（草案 §5.4）。任何字段的零值都表示「使用默认值」。
type TuningOptions struct {
	// MemTableCountLimit 是内存表（活跃的 + 等待刷盘的）的数量上限，达到后写入停顿（DU §3.3）。
	// 0 ⇒ 2；必须 ≥ 2（SC-53），否则活跃表写满时没有地方切换。
	// 对应：Pebble Options.MemTableStopWritesThreshold；Badger Options.NumMemtables；
	// LevelDB 无（固定一个活跃表加一个 immutable 表，相当于 2）。
	// 别名：MemTableStopWritesThreshold（SC-05）。
	MemTableCountLimit int
}

// withDefaults 返回填好默认值的副本：零值字段换成默认值，其余字段原样保留（负数留给 validate 拒绝）。
func (o Options) withDefaults() Options {
	if o.Comparer == nil {
		o.Comparer = DefaultComparer
	}
	if o.VFS == nil {
		o.VFS = vfs.Default()
	}
	if o.SyncMode == SyncDefault {
		o.SyncMode = SyncGroupCommit
	}
	if o.MemTableSize == 0 {
		o.MemTableSize = defaultMemTableSize
	}
	if o.Tuning.MemTableCountLimit == 0 {
		o.Tuning.MemTableCountLimit = defaultMemTableCountLimit
	}
	return o
}

// validate 检查取值范围（DU §2.5）。应在 withDefaults 之后调用。
// 不合法时返回的错误满足 errors.Is(err, ErrInvalidOptions)，并指出是哪个字段。
func (o Options) validate() error {
	if o.SyncMode > NoSync {
		return fmt.Errorf("%w: SyncMode = %d is out of range", ErrInvalidOptions, o.SyncMode)
	}
	if o.MemTableSize < minMemTableSize || o.MemTableSize > maxMemTableSize {
		return fmt.Errorf("%w: MemTableSize = %d, must be in [%d, %d]",
			ErrInvalidOptions, o.MemTableSize, minMemTableSize, maxMemTableSize)
	}
	if o.Tuning.MemTableCountLimit < 2 {
		return fmt.Errorf("%w: Tuning.MemTableCountLimit = %d, must be at least 2",
			ErrInvalidOptions, o.Tuning.MemTableCountLimit)
	}
	return nil
}

// 后续里程碑加入的字段（SC-61）。名字在 D03 §1.1 / §1.2 与 SC-05 中冻结，用到时再加入：
//
//	稳定级 Options：
//	  M1  EventListener（CommitGroup、Poisoned、Warning 回调，DU §3.4）
//	  M2  BlockSize、RestartInterval、IndexBlockSize、Compression、FilterBitsPerKey（格式参数，由文件自带，SC-44）
//	  M2  TotalMemoryBudget
//	实验级 TuningOptions：
//	  M2  BlockCacheSize、IndexFilterBudget、BytesPerSync、MaxManifestFileSize、ArenaBlockSize
//	  M3  MaxLevels、LevelMultiplier、BaseLevelSize、TargetFileSize、DynamicBaseLevel、
//	      L0CompactionThreshold、L0SlowdownWritesTrigger、L0StopWritesThreshold、L0CompactionConcurrency、
//	      MaxGrandparentOverlapBytes、ExpandedCompactionByteSizeLimit、CompactionDebtConcurrency
