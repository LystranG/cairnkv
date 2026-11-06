package base

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// allErrors 列出全部公开哨兵错误；数量必须与 SC-20 一致。
var allErrors = []error{
	ErrNotFound, ErrCorruption, ErrUnsupported, ErrEnginePoisoned, ErrClosed,
	ErrSequenceExhausted, ErrKeyTooLarge, ErrBatchTooLarge, ErrWriteStall, ErrInvalidOptions,
}

// TestSentinelErrorsDistinct 确认 10 个错误两两不同，且被包装后仍能用 errors.Is 识别。
func TestSentinelErrorsDistinct(t *testing.T) {
	if len(allErrors) != 10 {
		t.Fatalf("公开错误应为 10 个（SC-20），实际 %d 个", len(allErrors))
	}
	for i, a := range allErrors {
		if !strings.HasPrefix(a.Error(), "cairnkv: ") {
			t.Errorf("%q 没有 \"cairnkv: \" 前缀", a)
		}
		wrapped := fmt.Errorf("open 000002.wal: %w", a)
		for j, b := range allErrors {
			if got := errors.Is(wrapped, b); got != (i == j) {
				t.Errorf("errors.Is(包装后的 %q, %q) = %v", a, b, got)
			}
		}
	}
}

// TestCorruptionErrorf 确认构造出的错误属于 ErrCorruption，并保留上下文。
func TestCorruptionErrorf(t *testing.T) {
	err := CorruptionErrorf("%s: chunk at offset %d: bad checksum", "000002.wal", 48)
	if !errors.Is(err, ErrCorruption) {
		t.Fatalf("errors.Is(err, ErrCorruption) = false：%v", err)
	}
	const want = "cairnkv: corruption: 000002.wal: chunk at offset 48: bad checksum"
	if err.Error() != want {
		t.Errorf("Error() = %q，期望 %q", err.Error(), want)
	}
}
