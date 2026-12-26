package wal

import (
	"encoding/binary"

	"github.com/LystranG/cairnkv/internal/base"
)

// AppendUvarint32 以最短无符号 LEB128 追加 32 位整数（FF §0）。
func AppendUvarint32(dst []byte, v uint32) []byte {
	return binary.AppendUvarint(dst, uint64(v))
}

// DecodeUvarint32 解码无符号 LEB128 32 位整数，并强制检查最短编码与 32 位边界（FF §0、SC-32）。
// Go 标准库 binary.Uvarint 既不检查 32 位越界，也不拒绝 0x80 0x00 这类非最短编码，因此必须显式校验。
func DecodeUvarint32(b []byte) (val uint32, n int, err error) {
	var x uint32
	var shift uint
	for i := 0; i < len(b) && i < 5; i++ {
		c := b[i]
		if c < 0x80 {
			// 多字节编码的最后一字节为 0 说明存在多余的前导零位，违反最短编码规则。
			if i > 0 && c == 0 {
				return 0, 0, base.CorruptionErrorf("non-canonical uvarint32")
			}
			// 第 5 字节最多只能携带 4 位有效数据（28 + 4 = 32 位）。
			if i == 4 && c > 0x0f {
				return 0, 0, base.CorruptionErrorf("uvarint32 overflow")
			}
			return x | uint32(c)<<shift, i + 1, nil
		}
		x |= uint32(c&0x7f) << shift
		shift += 7
	}
	if len(b) >= 5 {
		return 0, 0, base.CorruptionErrorf("uvarint32 overflow")
	}
	return 0, 0, base.CorruptionErrorf("truncated uvarint32")
}

// DecodeUvarint64 解码无符号 LEB128 64 位整数，并强制检查最短编码与 64 位边界（FF §0）。
func DecodeUvarint64(b []byte) (val uint64, n int, err error) {
	var x uint64
	var shift uint
	for i := 0; i < len(b) && i < 10; i++ {
		c := b[i]
		if c < 0x80 {
			if i > 0 && c == 0 {
				return 0, 0, base.CorruptionErrorf("non-canonical uvarint64")
			}
			if i == 9 && c > 0x01 {
				return 0, 0, base.CorruptionErrorf("uvarint64 overflow")
			}
			return x | uint64(c)<<shift, i + 1, nil
		}
		x |= uint64(c&0x7f) << shift
		shift += 7
	}
	if len(b) >= 10 {
		return 0, 0, base.CorruptionErrorf("uvarint64 overflow")
	}
	return 0, 0, base.CorruptionErrorf("truncated uvarint64")
}
