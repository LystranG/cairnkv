package wal

import (
	"encoding/binary"
	"errors"

	"github.com/LystranG/cairnkv/vfs"
)

// Writer 顺序追加 WAL 逻辑记录并维护 syncedOffset（FF §2.2、DU §5.3）。
// Writer 本身不是并发安全的，由提交管线的单 leader 串行调用。
type Writer struct {
	file          vfs.File
	fileNum       uint64
	dbID          [16]byte
	base          uint32
	fileOffset    int64  // 包含用户态缓冲在内的逻辑文件长度
	flushedOffset int64  // 已通过 file.Write 写入内核的长度
	syncedOffset  int64  // 已通过 file.Sync 确认持久的长度（DU §5.3）
	buf           []byte // 尚未 write() 进内核的用户态缓冲
}

// NewWriter 创建 WAL 写入器并立即把 48 字节文件头写入内核（不自动 fsync；目录 fsync 由调用方按 D5 完成）。
func NewWriter(file vfs.File, fileNum uint64, dbID [16]byte) (*Writer, error) {
	hdr := EncodeHeader(MagicWAL, fileNum, dbID)
	if err := writeAll(file, hdr[:]); err != nil {
		return nil, err
	}
	return &Writer{
		file:          file,
		fileNum:       fileNum,
		dbID:          dbID,
		base:          DeriveBase(dbID, fileNum),
		fileOffset:    HeaderSize,
		flushedOffset: HeaderSize,
		syncedOffset:  0,
	}, nil
}

// Append 把一条非空逻辑记录按 32 KiB 物理块切分成 chunk 追加到用户态缓冲（FF §2.2）。
// 返回追加到缓冲区的字节数（含 chunk 头与块尾补零）。
func (w *Writer) Append(payload []byte) (int, error) {
	if len(payload) == 0 {
		return 0, errors.New("wal: cannot append empty record")
	}
	startLen := len(w.buf)
	rem := payload
	first := true
	logNum := uint32(w.fileNum)

	for len(rem) > 0 {
		blockOff := w.fileOffset % BlockSize
		avail := BlockSize - blockOff
		// 写入端不变量：上一条 chunk 写完时若剩余 < 20 字节已经立即补零，因此这里必然 ≥ 20。
		maxPayload := int(avail - ChunkHeaderSize)
		n := min(len(rem), maxPayload)

		var ctype ChunkType
		switch {
		case first && n == len(rem):
			ctype = ChunkFull
		case first:
			ctype = ChunkFirst
		case n == len(rem):
			ctype = ChunkLast
		default:
			ctype = ChunkMiddle
		}

		chunkOff := w.fileOffset
		var hdr [ChunkHeaderSize]byte
		binary.LittleEndian.PutUint16(hdr[4:6], uint16(n))
		hdr[6] = byte(ctype)
		binary.LittleEndian.PutUint32(hdr[7:11], logNum)
		binary.LittleEndian.PutUint64(hdr[11:19], uint64(w.syncedOffset))

		// checksum 覆盖 type ‖ logNum ‖ syncOffset ‖ payload，并加上下文修正（FF §2.2）。
		checkStart := len(w.buf)
		w.buf = append(w.buf, hdr[:]...)
		w.buf = append(w.buf, rem[:n]...)
		cs := CtxChecksum(w.buf[checkStart+6:], w.base, uint64(chunkOff))
		binary.LittleEndian.PutUint32(w.buf[checkStart:checkStart+4], cs)

		w.fileOffset += int64(ChunkHeaderSize + n)
		rem = rem[n:]
		first = false

		// 写入端规则 2：写完一个 chunk 后块内剩余空间 < 20 字节时，立即写零填满块尾。
		if left := BlockSize - (w.fileOffset % BlockSize); left < MinChunkSize {
			var zeros [MinChunkSize]byte
			w.buf = append(w.buf, zeros[:left]...)
			w.fileOffset += left
		}
	}
	return len(w.buf) - startLen, nil
}

// Flush 把用户态缓冲（含未满块）全部 write() 进内核，并更新 flushedOffset。
func (w *Writer) Flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	if err := writeAll(w.file, w.buf); err != nil {
		return err
	}
	w.flushedOffset += int64(len(w.buf))
	w.buf = w.buf[:0]
	return nil
}

// Sync 先写出用户态缓冲中的未满块，再调用 file.Sync()；成功后推进 syncedOffset（DU §5.3）。
// durability: define INV-1
func (w *Writer) Sync() error {
	if err := w.Flush(); err != nil {
		return err
	}
	if err := w.file.Sync(); err != nil {
		return err
	}
	w.syncedOffset = w.flushedOffset
	return nil
}

// Close 关闭底层文件句柄。Close 不隐式 Flush 或 Sync，便于毒化状态下的 E5 路径直接释放句柄。
func (w *Writer) Close() error {
	return w.file.Close()
}

// FileNum 返回本 WAL 的文件号。
func (w *Writer) FileNum() uint64 { return w.fileNum }

// Offset 返回当前逻辑文件长度（含缓冲）。
func (w *Writer) Offset() int64 { return w.fileOffset }

// FlushedOffset 返回已 write() 进内核的长度。
func (w *Writer) FlushedOffset() int64 { return w.flushedOffset }

// SyncedOffset 返回最近一次 Sync 成功时确认持久的长度。
func (w *Writer) SyncedOffset() int64 { return w.syncedOffset }

func writeAll(f vfs.File, p []byte) error {
	for len(p) > 0 {
		n, err := f.Write(p)
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("wal: short write")
		}
		p = p[n:]
	}
	return nil
}
