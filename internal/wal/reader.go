package wal

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/vfs"
)

// ChunkInfo 记录已解析的单个物理 chunk 元数据，供 cairnkv-cli dump 和测试检验使用。
type ChunkInfo struct {
	Offset       int64
	Length       uint16
	Type         ChunkType
	LogNum       uint32
	SyncOffset   uint64
	Checksum     uint32
	PaddingAfter int // 紧跟在本 chunk 之后的块尾补零字节数
}

// ReadResult 是读取单个 WAL 文件的结果。
type ReadResult struct {
	Header        FileHeader
	HeaderInvalid bool
	FileSize      int64
	Records       []Record
	Chunks        []ChunkInfo
	HasTornTail   bool
	TornOffset    int64 // DU §8.3 中的 X
	TornBytes     int64 // FileSize - TornOffset
	TornReason    string
}

// ReadFile 读取并校验一个 WAL 文件（FF §2、DU §8.3）。
//   - wantDBID 非 nil 时校验文件头中的 dbID；若文件头无效但 wantDBID 已知，仍用它做作证扫描；
//   - isLast 为 false 时，任何无效位置都直接报 ErrCorruption（INV-6）；
//   - isLast 为 true 时，遇到无效位置 X 后执行逐字节作证扫描（DU §8.3 3b），仅在无作证 chunk 时判为残尾。
func ReadFile(f vfs.File, fileNum uint64, wantDBID *[16]byte, isLast bool) (*ReadResult, error) {
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	return ParseBytes(data, fileNum, wantDBID, isLast)
}

// ParseBytes 对 WAL 原始字节执行完整的解析、结构检查与残尾判定（FF §2、DU §8.3）。
func ParseBytes(data []byte, fileNum uint64, wantDBID *[16]byte, isLast bool) (*ReadResult, error) {
	res := &ReadResult{FileSize: int64(len(data))}

	// 第 1 步：文件头判定（FF §2.1）。
	hdr, hdrInvalid, err := ParseHeader(data, MagicWAL, fileNum, wantDBID)
	if err != nil {
		return nil, err
	}
	if hdrInvalid {
		res.HeaderInvalid = true
		var baseHash uint32
		hasBase := false
		if wantDBID != nil {
			baseHash = DeriveBase(*wantDBID, fileNum)
			hasBase = true
		}
		return handleInvalidTail(res, data, fileNum, baseHash, hasBase, 0, "invalid WAL header", isLast)
	}
	res.Header = hdr
	baseHash := DeriveBase(hdr.DBID, fileNum)

	// 第 2 步：顺序解析物理块与 chunk，遇到第一个无效位置或结构错误为止。
	var (
		pos            int64 = HeaderSize
		inRecord       bool
		recStart       int64
		recBuf         []byte
		prevSyncOffset uint64
		logNumWant     = uint32(fileNum)
		total          = int64(len(data))
	)

	invalidAt := func(p int64, reason string) (*ReadResult, error) {
		x := p
		if inRecord {
			x = recStart
		}
		return handleInvalidTail(res, data, fileNum, baseHash, true, x, reason, isLast)
	}

	for pos < total {
		blockRem := BlockSize - (pos % BlockSize)
		if blockRem < MinChunkSize {
			// 块尾不足 20 字节：必须存在完整补零且全为零字节。
			end := pos + blockRem
			if end > total {
				return invalidAt(pos, "truncated block tail padding")
			}
			for i := pos; i < end; i++ {
				if data[i] != 0 {
					return invalidAt(pos, fmt.Sprintf("non-zero byte 0x%02x in block tail padding at offset %d", data[i], i))
				}
			}
			if len(res.Chunks) > 0 {
				res.Chunks[len(res.Chunks)-1].PaddingAfter = int(blockRem)
			}
			pos = end
			continue
		}

		// 必须装得下 19 字节 chunk 头。
		if pos+ChunkHeaderSize > total {
			return invalidAt(pos, "truncated chunk header")
		}
		cs := binary.LittleEndian.Uint32(data[pos : pos+4])
		length := binary.LittleEndian.Uint16(data[pos+4 : pos+6])
		ctype := ChunkType(data[pos+6])
		logNum := binary.LittleEndian.Uint32(data[pos+7 : pos+11])
		syncOff := binary.LittleEndian.Uint64(data[pos+11 : pos+19])

		if ctype < ChunkFull || ctype > ChunkLast || length == 0 {
			return invalidAt(pos, fmt.Sprintf("invalid chunk type=%d or length=%d", ctype, length))
		}
		chunkLen := int64(ChunkHeaderSize) + int64(length)
		if chunkLen > blockRem {
			return invalidAt(pos, "chunk crosses block boundary")
		}
		if pos+chunkLen > total {
			return invalidAt(pos, "truncated chunk payload")
		}
		if logNum != logNumWant {
			return invalidAt(pos, fmt.Sprintf("chunk logNum=%d != %d", logNum, logNumWant))
		}
		gotCS := CtxChecksum(data[pos+6:pos+chunkLen], baseHash, uint64(pos))
		if cs != gotCS {
			return invalidAt(pos, fmt.Sprintf("chunk checksum mismatch at offset %d", pos))
		}

		// 校验和已通过：以下均属结构错误，不论位于文件何处一律报 ErrCorruption（FF §2.2、SC-50）。
		if syncOff > uint64(pos) {
			return nil, base.CorruptionErrorf("wal %06d: chunk at offset %d has syncOffset %d > offset", fileNum, pos, syncOff)
		}
		if syncOff < prevSyncOffset {
			return nil, base.CorruptionErrorf("wal %06d: chunk at offset %d has decreasing syncOffset %d < %d", fileNum, pos, syncOff, prevSyncOffset)
		}
		if !inRecord {
			if ctype != ChunkFull && ctype != ChunkFirst {
				return nil, base.CorruptionErrorf("wal %06d: unexpected %s chunk outside record at offset %d", fileNum, ctype, pos)
			}
		} else {
			if ctype != ChunkMiddle && ctype != ChunkLast {
				return nil, base.CorruptionErrorf("wal %06d: unexpected %s chunk inside record at offset %d", fileNum, ctype, pos)
			}
		}

		prevSyncOffset = syncOff
		res.Chunks = append(res.Chunks, ChunkInfo{
			Offset:     pos,
			Length:     length,
			Type:       ctype,
			LogNum:     logNum,
			SyncOffset: syncOff,
			Checksum:   cs,
		})

		payload := data[pos+ChunkHeaderSize : pos+chunkLen]
		switch ctype {
		case ChunkFull:
			rec, err := DecodeRecord(payload)
			if err != nil {
				return nil, fmt.Errorf("wal %06d record at offset %d: %w", fileNum, pos, err)
			}
			res.Records = append(res.Records, rec)
		case ChunkFirst:
			inRecord = true
			recStart = pos
			recBuf = append(recBuf[:0], payload...)
		case ChunkMiddle:
			recBuf = append(recBuf, payload...)
		case ChunkLast:
			recBuf = append(recBuf, payload...)
			rec, err := DecodeRecord(recBuf)
			if err != nil {
				return nil, fmt.Errorf("wal %06d record at offset %d: %w", fileNum, recStart, err)
			}
			res.Records = append(res.Records, rec)
			inRecord = false
			recBuf = recBuf[:0]
		}
		pos += chunkLen
	}

	if inRecord {
		return handleInvalidTail(res, data, fileNum, baseHash, true, recStart, "unterminated fragmented record at EOF", isLast)
	}
	return res, nil
}

// handleInvalidTail 执行 DU §8.3 第 3 步：非最后 WAL 立即报错；最后 WAL 从 X+1 逐字节扫描作证 chunk。
func handleInvalidTail(
	res *ReadResult,
	data []byte,
	fileNum uint64,
	baseHash uint32,
	hasBase bool,
	x int64,
	reason string,
	isLast bool,
) (*ReadResult, error) {
	if !isLast {
		return nil, base.CorruptionErrorf("wal %06d (non-last): invalid data at offset %d: %s", fileNum, x, reason)
	}
	if hasBase {
		if witnessOff, witnessSync, ok := findWitnessChunk(data, x, fileNum, baseHash); ok {
			return nil, base.CorruptionErrorf(
				"wal %06d: synced region corrupted at offset %d (%s), witnessed by chunk at offset %d with syncOffset %d",
				fileNum, x, reason, witnessOff, witnessSync,
			)
		}
	}
	res.HasTornTail = true
	res.TornOffset = x
	res.TornBytes = int64(len(data)) - x
	res.TornReason = reason
	return res, nil
}

// findWitnessChunk 从 x+1 开始逐字节扫描到文件尾（含 x 所在块的剩余部分），
// 寻找任意满足 DU §8.3 第 3b 步且 syncOffset > x 的合法 chunk。
func findWitnessChunk(data []byte, x int64, fileNum uint64, baseHash uint32) (witnessOff int64, witnessSync uint64, found bool) {
	total := int64(len(data))
	logNumWant := uint32(fileNum)
	for p := x + 1; p+MinChunkSize <= total; p++ {
		blockRem := BlockSize - (p % BlockSize)
		if blockRem < MinChunkSize {
			continue
		}
		ctype := ChunkType(data[p+6])
		if ctype < ChunkFull || ctype > ChunkLast {
			continue
		}
		length := binary.LittleEndian.Uint16(data[p+4 : p+6])
		if length == 0 {
			continue
		}
		chunkLen := int64(ChunkHeaderSize) + int64(length)
		if chunkLen > blockRem || p+chunkLen > total {
			continue
		}
		if binary.LittleEndian.Uint32(data[p+7:p+11]) != logNumWant {
			continue
		}
		syncOff := binary.LittleEndian.Uint64(data[p+11 : p+19])
		if syncOff > uint64(p) || syncOff <= uint64(x) {
			continue
		}
		cs := binary.LittleEndian.Uint32(data[p : p+4])
		if cs == CtxChecksum(data[p+6:p+chunkLen], baseHash, uint64(p)) {
			return p, syncOff, true
		}
	}
	return 0, 0, false
}
