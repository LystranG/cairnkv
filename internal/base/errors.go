package base

import (
	"errors"
	"fmt"
)

// 公开哨兵错误，共 10 个（SC-20、SC-39、SC-55）。根包 errors.go 原样重新导出，
// 并在那里说明每个错误由哪些 API、在什么时刻返回（DU §2.4）。
//
// 调用方一律用 errors.Is 判断，不比较错误字符串：引擎返回的错误通常带上下文包装。
var (
	ErrNotFound          = errors.New("cairnkv: not found")
	ErrCorruption        = errors.New("cairnkv: corruption")
	ErrUnsupported       = errors.New("cairnkv: unsupported")
	ErrEnginePoisoned    = errors.New("cairnkv: engine poisoned")
	ErrClosed            = errors.New("cairnkv: closed")
	ErrSequenceExhausted = errors.New("cairnkv: sequence number exhausted")
	ErrKeyTooLarge       = errors.New("cairnkv: key too large")
	ErrBatchTooLarge     = errors.New("cairnkv: batch too large")
	ErrWriteStall        = errors.New("cairnkv: write stall")
	ErrInvalidOptions    = errors.New("cairnkv: invalid options")
)

// CorruptionErrorf 构造一个数据损坏错误：errors.Is(err, ErrCorruption) 为真，
// 错误信息里带上调用方给出的上下文（哪个文件、哪个偏移、哪条规则不满足）。
//
// 例：CorruptionErrorf("%s: chunk at offset %d: bad checksum", name, off)
// 得到 "cairnkv: corruption: 000002.wal: chunk at offset 48: bad checksum"。
func CorruptionErrorf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrCorruption, fmt.Sprintf(format, args...))
}
