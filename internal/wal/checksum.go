package wal

import (
	"encoding/binary"
	"hash/crc32"
	"math/bits"
)

// crc32cTable 是 Castagnoli 多项式的只读查表，整个包共用。
var crc32cTable = crc32.MakeTable(crc32.Castagnoli)

const crcMaskDelta uint32 = 0xa282ead8

// CRC32C 计算 Castagnoli CRC32C（FF §0）。
func CRC32C(data []byte) uint32 {
	return crc32.Checksum(data, crc32cTable)
}

// MaskedCRC32C 返回 LevelDB 约定的掩码校验和：rotr32(crc32c(x), 15) + 0xa282ead8（模 2^32）。
func MaskedCRC32C(data []byte) uint32 {
	c := CRC32C(data)
	return bits.RotateLeft32(c, -15) + crcMaskDelta
}

// DeriveBase 从 dbID 与 fileNum 派生上下文校验和基值（FF §0、I-3）。
// 若 crc32c 结果为 0，则取 1，避免修正值退化。
func DeriveBase(dbID [16]byte, fileNum uint64) uint32 {
	var buf [24]byte
	copy(buf[:16], dbID[:])
	binary.LittleEndian.PutUint64(buf[16:], fileNum)
	b := CRC32C(buf[:])
	if b == 0 {
		return 1
	}
	return b
}

// Modifier 计算 RocksDB format_version 6 约定的位置修正值：base XOR (lo32(off) + hi32(off))（FF §0）。
func Modifier(base uint32, offset uint64) uint32 {
	lo := uint32(offset)
	hi := uint32(offset >> 32)
	return base ^ (lo + hi)
}

// CtxChecksum 返回绑定了文件身份（base）与文件内起始偏移（offset）的上下文校验和（FF §0）。
func CtxChecksum(data []byte, base uint32, offset uint64) uint32 {
	return MaskedCRC32C(data) + Modifier(base, offset)
}
