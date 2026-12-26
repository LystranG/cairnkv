package wal

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
)

// 文件头与物理块格式常量（FF §2.1、§2.2、SC-08、SC-11）。
const (
	FormatVersion   uint16 = 1
	HeaderSize             = 48
	BlockSize              = 32768
	ChunkHeaderSize        = 19
	MinChunkSize           = ChunkHeaderSize + 1 // 20 字节：19B chunk 头 + 至少 1B payload
)

// 文件魔数（8 字节 ASCII，按字节写入不当整数处理，SC-11）。
var (
	MagicWAL = [8]byte{'C', 'a', 'i', 'r', 'n', 'W', 'A', 'L'}
	MagicMAN = [8]byte{'C', 'a', 'i', 'r', 'n', 'M', 'A', 'N'}
)

// ChunkType 表示逻辑记录在物理块中的分段类型（FF §2.2）。
type ChunkType uint8

const (
	ChunkFull   ChunkType = 1
	ChunkFirst  ChunkType = 2
	ChunkMiddle ChunkType = 3
	ChunkLast   ChunkType = 4
)

// String 返回可读的分段类型名。
func (t ChunkType) String() string {
	switch t {
	case ChunkFull:
		return "FULL"
	case ChunkFirst:
		return "FIRST"
	case ChunkMiddle:
		return "MIDDLE"
	case ChunkLast:
		return "LAST"
	default:
		return fmt.Sprintf("UNKNOWN(%d)", uint8(t))
	}
}

// FileHeader 表示 48 字节的 WAL / MANIFEST 文件头（FF §2.1）。
type FileHeader struct {
	Magic         [8]byte
	FormatVersion uint16
	Flags         uint16
	BlockSize     uint32
	FileNum       uint64
	DBID          [16]byte
	Reserved      uint32
	Checksum      uint32
}

// EncodeHeader 编码 48 字节文件头，并在 [44..48) 填入不含上下文修正的 maskedCRC32C。
func EncodeHeader(magic [8]byte, fileNum uint64, dbID [16]byte) [HeaderSize]byte {
	var buf [HeaderSize]byte
	copy(buf[0:8], magic[:])
	binary.LittleEndian.PutUint16(buf[8:10], FormatVersion)
	binary.LittleEndian.PutUint16(buf[10:12], 0) // flags
	binary.LittleEndian.PutUint32(buf[12:16], BlockSize)
	binary.LittleEndian.PutUint64(buf[16:24], fileNum)
	copy(buf[24:40], dbID[:])
	binary.LittleEndian.PutUint32(buf[40:44], 0) // reserved
	binary.LittleEndian.PutUint32(buf[44:48], MaskedCRC32C(buf[:44]))
	return buf
}

// ParseHeader 按 FF §2.1 的四步顺序解析文件头：
//  1. 短于 48B、全零或魔数不符 ⇒ headerInvalid=true, err=nil（调用方按 X=0 交 DU §8.3 处理）；
//  2. 魔数正确且 formatVersion > 1 ⇒ ErrUnsupported（先于校验和检查，因为新版本头部布局可能不同）；
//  3. headerChecksum 错 ⇒ headerInvalid=true, err=nil；
//  4. 校验和正确但字段取值不合法、fileNum 或 dbID 不符 ⇒ ErrCorruption。
//
// wantDBID 为 nil 时不校验 dbID（用于 M1 T2 探测首个有效 WAL 的 dbID）。
func ParseHeader(buf []byte, wantMagic [8]byte, wantFileNum uint64, wantDBID *[16]byte) (hdr FileHeader, headerInvalid bool, err error) {
	if len(buf) < HeaderSize {
		return FileHeader{}, true, nil
	}
	var zeros [HeaderSize]byte
	if bytes.Equal(buf[:HeaderSize], zeros[:]) {
		return FileHeader{}, true, nil
	}
	copy(hdr.Magic[:], buf[0:8])
	if hdr.Magic != wantMagic {
		return FileHeader{}, true, nil
	}
	hdr.FormatVersion = binary.LittleEndian.Uint16(buf[8:10])
	// 第 2 步必须在校验和之前执行，防止未来版本改动头部布局时被误判成头部损坏。
	if hdr.FormatVersion > FormatVersion {
		return hdr, false, fmt.Errorf("%w: wal format version %d", base.ErrUnsupported, hdr.FormatVersion)
	}
	hdr.Flags = binary.LittleEndian.Uint16(buf[10:12])
	hdr.BlockSize = binary.LittleEndian.Uint32(buf[12:16])
	hdr.FileNum = binary.LittleEndian.Uint64(buf[16:24])
	copy(hdr.DBID[:], buf[24:40])
	hdr.Reserved = binary.LittleEndian.Uint32(buf[40:44])
	hdr.Checksum = binary.LittleEndian.Uint32(buf[44:48])

	if hdr.Checksum != MaskedCRC32C(buf[:44]) {
		return FileHeader{}, true, nil
	}
	// 第 4 步：校验和正确说明字节并非崩溃撕裂，字段违规一律按结构损坏处理。
	if hdr.FormatVersion == 0 {
		return hdr, false, base.CorruptionErrorf("wal header formatVersion is 0")
	}
	if hdr.Flags != 0 {
		return hdr, false, base.CorruptionErrorf("wal header flags = %d, want 0", hdr.Flags)
	}
	if hdr.BlockSize != BlockSize {
		return hdr, false, base.CorruptionErrorf("wal header blockSize = %d, want %d", hdr.BlockSize, BlockSize)
	}
	if hdr.Reserved != 0 {
		return hdr, false, base.CorruptionErrorf("wal header reserved = %d, want 0", hdr.Reserved)
	}
	if hdr.FileNum != wantFileNum {
		return hdr, false, base.CorruptionErrorf("wal header fileNum = %d, filename has %d", hdr.FileNum, wantFileNum)
	}
	if wantDBID != nil && hdr.DBID != *wantDBID {
		return hdr, false, base.CorruptionErrorf("wal header dbID mismatch (file belongs to another database)")
	}
	return hdr, false, nil
}

// Entry 表示 WAL 逻辑记录（批次）中的单条变更（FF §2.3）。
type Entry struct {
	Kind  keys.Kind // KindSet 或 KindDelete
	Key   []byte
	Value []byte // 仅 KindSet 有效
}

// Record 表示一条 WAL 逻辑记录，对应一次批量原子写入（FF §2.3）。
type Record struct {
	BaseSeq uint64
	Entries []Entry
}

// EncodeRecord 把批次编码为 WAL 逻辑记录字节串（FF §2.3），追加到 dst 并返回。
func EncodeRecord(dst []byte, baseSeq uint64, entries []Entry) ([]byte, error) {
	if len(entries) == 0 {
		return nil, base.CorruptionErrorf("wal record has zero entries")
	}
	count := uint64(len(entries))
	if count > 0xffffffff {
		return nil, base.CorruptionErrorf("wal record count %d exceeds uint32", count)
	}
	if err := checkSeqRange(baseSeq, uint32(count)); err != nil {
		return nil, err
	}
	dst = binary.LittleEndian.AppendUint64(dst, baseSeq)
	dst = binary.LittleEndian.AppendUint32(dst, uint32(count))
	for _, e := range entries {
		if e.Kind != keys.KindSet && e.Kind != keys.KindDelete {
			return nil, base.CorruptionErrorf("invalid wal entry kind %d", e.Kind)
		}
		if uint64(len(e.Key)) > 0xffffffff {
			return nil, base.CorruptionErrorf("wal entry key length %d exceeds uint32", len(e.Key))
		}
		dst = append(dst, byte(e.Kind))
		dst = AppendUvarint32(dst, uint32(len(e.Key)))
		dst = append(dst, e.Key...)
		if e.Kind == keys.KindSet {
			if uint64(len(e.Value)) > 0xffffffff {
				return nil, base.CorruptionErrorf("wal entry value length %d exceeds uint32", len(e.Value))
			}
			dst = AppendUvarint32(dst, uint32(len(e.Value)))
			dst = append(dst, e.Value...)
		}
	}
	return dst, nil
}

// DecodeRecord 按 FF §2.3 解析一条完整的逻辑记录；任何格式或边界违规一律返回 ErrCorruption。
func DecodeRecord(data []byte) (Record, error) {
	if len(data) < 12 {
		return Record{}, base.CorruptionErrorf("wal record too short: %d bytes", len(data))
	}
	baseSeq := binary.LittleEndian.Uint64(data[0:8])
	count := binary.LittleEndian.Uint32(data[8:12])
	if count == 0 {
		return Record{}, base.CorruptionErrorf("wal record count is 0")
	}
	if err := checkSeqRange(baseSeq, count); err != nil {
		return Record{}, err
	}
	rest := data[12:]
	// 防止恶意构造超大 count 触发 OOM：每条记录至少占 2 字节（kind + keyLen）。
	if uint64(count) > uint64(len(rest)/2) {
		return Record{}, base.CorruptionErrorf("wal record count %d exceeds remaining %d bytes", count, len(rest))
	}
	entries := make([]Entry, 0, count)
	for i := range count {
		if len(rest) == 0 {
			return Record{}, base.CorruptionErrorf("wal record truncated at entry %d", i)
		}
		kind := keys.Kind(rest[0])
		rest = rest[1:]
		if kind != keys.KindSet && kind != keys.KindDelete {
			return Record{}, base.CorruptionErrorf("wal record entry %d has invalid kind %d", i, kind)
		}
		keyLen, n, err := DecodeUvarint32(rest)
		if err != nil {
			return Record{}, fmt.Errorf("wal record entry %d keyLen: %w", i, err)
		}
		rest = rest[n:]
		if uint64(keyLen) > uint64(len(rest)) {
			return Record{}, base.CorruptionErrorf("wal record entry %d key length %d exceeds remaining %d bytes", i, keyLen, len(rest))
		}
		key := append([]byte(nil), rest[:keyLen]...)
		rest = rest[keyLen:]

		var val []byte
		if kind == keys.KindSet {
			valLen, n, err := DecodeUvarint32(rest)
			if err != nil {
				return Record{}, fmt.Errorf("wal record entry %d valueLen: %w", i, err)
			}
			rest = rest[n:]
			if uint64(valLen) > uint64(len(rest)) {
				return Record{}, base.CorruptionErrorf("wal record entry %d value length %d exceeds remaining %d bytes", i, valLen, len(rest))
			}
			val = append([]byte(nil), rest[:valLen]...)
			rest = rest[valLen:]
		}
		entries = append(entries, Entry{Kind: kind, Key: key, Value: val})
	}
	if len(rest) != 0 {
		return Record{}, base.CorruptionErrorf("wal record has %d trailing bytes", len(rest))
	}
	return Record{BaseSeq: baseSeq, Entries: entries}, nil
}

// checkSeqRange 按 FF §2.3 的防 uint64 回绕写法检查序号范围。
func checkSeqRange(baseSeq uint64, count uint32) error {
	if baseSeq < keys.SeqMin || baseSeq > keys.SeqMaxUser || uint64(count-1) > keys.SeqMaxUser-baseSeq {
		return base.CorruptionErrorf("wal record sequence range [base=%d, count=%d] out of [%d, %d]",
			baseSeq, count, keys.SeqMin, keys.SeqMaxUser)
	}
	return nil
}

// FormatFileName 返回符合 FF §6 约定的 WAL 文件名（至少 6 位十进制左补零）。
func FormatFileName(fileNum uint64) string {
	return fmt.Sprintf("%06d.wal", fileNum)
}

// ParseFileName 解析符合 FF §6 模式 ^\d{6,}\.wal$ 的文件名。
func ParseFileName(name string) (fileNum uint64, ok bool) {
	stem, hasSuffix := strings.CutSuffix(name, ".wal")
	if !hasSuffix || len(stem) < 6 {
		return 0, false
	}
	for i := range len(stem) {
		if stem[i] < '0' || stem[i] > '9' {
			return 0, false
		}
	}
	num, err := strconv.ParseUint(stem, 10, 64)
	if err != nil {
		return 0, false
	}
	return num, true
}
