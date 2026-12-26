package keys

import (
	"encoding/binary"

	"github.com/LystranG/cairnkv/internal/base"
)

// Kind 表示内部键与 WAL 条目的操作类型（SC-03，FF §1）。
// 0 固定为 Invalid，防止被清零的区域被静默当成删除（AS-2）。
type Kind uint8

const (
	KindInvalid Kind = 0   // 任何位置出现均报 ErrCorruption
	KindSet     Kind = 1   // 写入键值对
	KindDelete  Kind = 2   // 墓碑删除
	KindSeek    Kind = 255 // 仅用于查找目标（user_key ‖ trailer(S, 255)）与索引分隔键（SeqMax, 255）
)

// 序号常量与边界（SC-27，FF §1，DU §4.1、§4.5）。
const (
	// TrailerSize 是内部键尾部小端 uint64 的字节长度。
	TrailerSize = 8

	// SeqReservedMax 是保留序号的上界，也是新库 allocSeq / visibleSeq / LastSequence 的初值（DU §4.1）。
	SeqReservedMax uint64 = 9
	// SeqMin 是首个合法的用户数据序号。
	SeqMin uint64 = 10
	// SeqMaxUser 是用户数据序号的最大合法值（2^56 − 2）。超过此值返回 ErrSequenceExhausted，不回绕。
	SeqMaxUser uint64 = (1 << 56) - 2
	// SeqMax 是 56 位序号的哨兵值（2^56 − 1），只与 KindSeek 配对。
	SeqMax uint64 = (1 << 56) - 1
	// SeqWarnThreshold 是序号耗尽告警阈值（0.9 × 2^56，DU §4.5）。
	SeqWarnThreshold uint64 = (1 << 56) / 10 * 9
)

// MakeTrailer 把 56 位序号与 8 位类型打包成 trailer 整数值：(seq << 8) | kind。
func MakeTrailer(seq uint64, kind Kind) uint64 {
	return (seq << 8) | uint64(kind)
}

// ParseTrailer 把 trailer 拆回 56 位序号与 8 位类型。
func ParseTrailer(trailer uint64) (seq uint64, kind Kind) {
	return trailer >> 8, Kind(trailer & 0xff)
}

// AppendInternalKey 把 userKey ‖ trailer(seq, kind) 追加到 dst 后返回。
func AppendInternalKey(dst, userKey []byte, seq uint64, kind Kind) []byte {
	dst = append(dst, userKey...)
	return binary.LittleEndian.AppendUint64(dst, MakeTrailer(seq, kind))
}

// MakeInternalKey 分配并返回编码好的内部键切片。
func MakeInternalKey(userKey []byte, seq uint64, kind Kind) []byte {
	dst := make([]byte, 0, len(userKey)+TrailerSize)
	return AppendInternalKey(dst, userKey, seq, kind)
}

// MakeSeekKey 构造快照序号 seq 对应的点查/定位目标：userKey ‖ trailer(seq, KindSeek)。
// 由于 KindSeek = 255 大于所有数据键的 kind，它在 InternalCompare 下严格排在同一用户键所有 seq ≤ S 的版本之前。
func MakeSeekKey(userKey []byte, seq uint64) []byte {
	return MakeInternalKey(userKey, seq, KindSeek)
}

// ParseInternalKey 拆解内部键字节串，只检查长度是否至少 8 字节，不校验 seq/kind 合法性。
// 返回的 userKey 与输入共享底层数组。
func ParseInternalKey(ikey []byte) (userKey []byte, seq uint64, kind Kind, err error) {
	if len(ikey) < TrailerSize {
		return nil, 0, KindInvalid, base.CorruptionErrorf("internal key too short: %d bytes", len(ikey))
	}
	split := len(ikey) - TrailerSize
	trailer := binary.LittleEndian.Uint64(ikey[split:])
	seq, kind = ParseTrailer(trailer)
	return ikey[:split], seq, kind, nil
}

// ValidateDataKey 校验并解析数据键：要求 seq ∈ [10, 2^56−2] 且 kind ∈ {KindSet, KindDelete}（FF §1）。
func ValidateDataKey(ikey []byte) (userKey []byte, seq uint64, kind Kind, err error) {
	userKey, seq, kind, err = ParseInternalKey(ikey)
	if err != nil {
		return nil, 0, KindInvalid, err
	}
	if kind != KindSet && kind != KindDelete {
		return nil, 0, KindInvalid, base.CorruptionErrorf("invalid data key kind %d", kind)
	}
	if seq < SeqMin || seq > SeqMaxUser {
		return nil, 0, KindInvalid, base.CorruptionErrorf("data key sequence %d out of range [%d, %d]", seq, SeqMin, SeqMaxUser)
	}
	return userKey, seq, kind, nil
}

// ValidateSeekKey 校验并解析索引查找键：要求 seq == SeqMax 且 kind == KindSeek（FF §1）。
func ValidateSeekKey(ikey []byte) (userKey []byte, seq uint64, kind Kind, err error) {
	userKey, seq, kind, err = ParseInternalKey(ikey)
	if err != nil {
		return nil, 0, KindInvalid, err
	}
	if seq != SeqMax || kind != KindSeek {
		return nil, 0, KindInvalid, base.CorruptionErrorf("invalid seek key (seq=%d, kind=%d)", seq, kind)
	}
	return userKey, seq, kind, nil
}

// ValidateInternalKey 校验任意持久化内部键：只接受合法数据键或合法查找键（FF §1）。
func ValidateInternalKey(ikey []byte) (userKey []byte, seq uint64, kind Kind, err error) {
	userKey, seq, kind, err = ParseInternalKey(ikey)
	if err != nil {
		return nil, 0, KindInvalid, err
	}
	if (kind == KindSet || kind == KindDelete) && seq >= SeqMin && seq <= SeqMaxUser {
		return userKey, seq, kind, nil
	}
	if kind == KindSeek && seq == SeqMax {
		return userKey, seq, kind, nil
	}
	return nil, 0, KindInvalid, base.CorruptionErrorf("invalid internal key (seq=%d, kind=%d)", seq, kind)
}

// UserKey 返回已验证内部键的用户键部分（与输入共享底层数组）。调用方保证 len(ikey) ≥ 8。
func UserKey(ikey []byte) []byte {
	return ikey[:len(ikey)-TrailerSize]
}

// Trailer 返回已验证内部键的 trailer 整数值。调用方保证 len(ikey) ≥ 8。
func Trailer(ikey []byte) uint64 {
	return binary.LittleEndian.Uint64(ikey[len(ikey)-TrailerSize:])
}

// InternalCompare 定义内部键的唯一全序（FF §1）：
// 先按 cmp.Compare 升序比较用户键；用户键相等时解码小端 uint64 trailer 并按数值降序比较。
// 调用方保证 a、b 长度至少为 8 字节（未验证的字节串应先经 Validate* 检查）。
func InternalCompare(cmp base.Comparer, a, b []byte) int {
	if c := cmp.Compare(a[:len(a)-TrailerSize], b[:len(b)-TrailerSize]); c != 0 {
		return c
	}
	// trailer 按小端存储，不能直接做字节序比较，否则 256 (0x0100) 会错排在 255 (0x00ff) 之后。
	ta := binary.LittleEndian.Uint64(a[len(a)-TrailerSize:])
	tb := binary.LittleEndian.Uint64(b[len(b)-TrailerSize:])
	switch {
	case ta > tb:
		return -1
	case ta < tb:
		return 1
	default:
		return 0
	}
}
