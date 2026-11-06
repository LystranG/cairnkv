package cairnkv

import "github.com/LystranG/cairnkv/internal/base"

// 公开错误共 10 个（SC-20）。它们与 internal/base 中的定义是同一个值，
// 所以无论错误来自哪一层，都可以用 errors.Is 判断。引擎返回的错误通常带上下文包装，
// 不要比较错误字符串。各错误的判定时刻与批次结局见 docs/durability.md §2.4（INV-8）。
var (
	// ErrNotFound：读取的键不存在。
	ErrNotFound = base.ErrNotFound

	// ErrCorruption：磁盘上的结构不合法，例如校验和不符、已同步区域损坏、
	// 文件属于另一个库（I-3）。合并遇到损坏、停写因此无法解除时，写入也返回它（ST-4）。
	ErrCorruption = base.ErrCorruption

	// ErrUnsupported：能识别、但本构建不支持，例如更高的格式版本、预留的压缩类型、
	// 必须理解的自定义字段（SC-39）。
	ErrUnsupported = base.ErrUnsupported

	// ErrEnginePoisoned：引擎遇到同步失败等无法安全继续的 I/O 错误，已进入毒化状态（DU §9）。
	// 收到它的写入，结局未知：重开后可能出现，也可能不出现。之后只能 Close 并重新 Open。
	ErrEnginePoisoned = base.ErrEnginePoisoned

	// ErrClosed：DB 已关闭。重复调用 Close 也返回它（DU §10）。
	ErrClosed = base.ErrClosed

	// ErrSequenceExhausted：序号已用尽（用户序号上限为 2^56 − 2，DU §4.5），批次绝不生效。
	ErrSequenceExhausted = base.ErrSequenceExhausted

	// ErrKeyTooLarge：键超过 64 KiB（SC-09），在写 WAL 之前判定。
	ErrKeyTooLarge = base.ErrKeyTooLarge

	// ErrBatchTooLarge：批次的内存表占用估算超过 MemTableSize / 2（SC-53），在写 WAL 之前判定。
	ErrBatchTooLarge = base.ErrBatchTooLarge

	// ErrWriteStall：处于停写状态，且本次写入选择了 StallReturnError（DU §3.3）。
	ErrWriteStall = base.ErrWriteStall

	// ErrInvalidOptions：Options 或 WriteOptions 取值非法，或比较器与库中记录的不一致（SC-39）。
	ErrInvalidOptions = base.ErrInvalidOptions
)
