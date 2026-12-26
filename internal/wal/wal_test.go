package wal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
	"github.com/LystranG/cairnkv/vfs"
)

func testDBID() [16]byte {
	var id [16]byte
	for i := range id {
		id[i] = byte(i + 1)
	}
	return id
}

// TestINV1SyncFlushesPartialBlockBeforeFsync 验证 INV-1：记录落在未满块内时，Sync 先写出再 fsync。
func TestINV1SyncFlushesPartialBlockBeforeFsync(t *testing.T) {
	mem := vfs.NewMem()
	f, err := mem.Create("/000002.wal")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	dbID := testDBID()
	w, err := NewWriter(f, 2, dbID)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	if err := vfs.SyncDir(mem, "/"); err != nil {
		t.Fatalf("SyncDir: %v", err)
	}
	rec, err := EncodeRecord(nil, 10, []Entry{{Kind: keys.KindSet, Key: []byte("k1"), Value: []byte("v1")}})
	if err != nil {
		t.Fatalf("EncodeRecord: %v", err)
	}
	if _, err := w.Append(rec); err != nil {
		t.Fatalf("Append: %v", err)
	}
	// 只 Append 不 Sync：系统崩溃后数据还没持久。
	crashedBefore := mem.CrashClone(vfs.SystemCrash)
	rf0, err := crashedBefore.Open("/000002.wal")
	if err != nil {
		t.Fatalf("Open before sync: %v", err)
	}
	res0, err := ReadFile(rf0, 2, &dbID, true)
	rf0.Close()
	if err != nil || !res0.HeaderInvalid || !res0.HasTornTail {
		t.Fatalf("before Sync expected empty/torn file, got res=%+v err=%v", res0, err)
	}

	// 调用 Sync（INV-1）：未满块应先写出并 fsync，系统崩溃后完整可读，且 syncedOffset 推进。
	if err := w.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if w.SyncedOffset() != w.Offset() {
		t.Fatalf("SyncedOffset=%d != Offset=%d", w.SyncedOffset(), w.Offset())
	}
	crashedAfter := mem.CrashClone(vfs.SystemCrash)
	rf1, err := crashedAfter.Open("/000002.wal")
	if err != nil {
		t.Fatalf("Open after sync: %v", err)
	}
	defer rf1.Close()
	res1, err := ReadFile(rf1, 2, &dbID, true)
	if err != nil {
		t.Fatalf("ReadFile after sync: %v", err)
	}
	if res1.HasTornTail || len(res1.Records) != 1 || string(res1.Records[0].Entries[0].Value) != "v1" {
		t.Fatalf("unexpected after-sync read: %+v", res1)
	}
}

// TestWitnessScanCatchesSameBlockSyncedCorruption 验证 I-1 / SC-50：
// 同一 32 KiB 块内，一次 fsync 之后再写出的 chunk 可以作证，抓出已同步区域内的位翻转。
func TestWitnessScanCatchesSameBlockSyncedCorruption(t *testing.T) {
	mem := vfs.NewMem()
	f, err := mem.Create("/000002.wal")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	dbID := testDBID()
	w, err := NewWriter(f, 2, dbID)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}

	rec1, _ := EncodeRecord(nil, 10, []Entry{{Kind: keys.KindSet, Key: []byte("a"), Value: []byte("111")}})
	if _, err := w.Append(rec1); err != nil {
		t.Fatalf("Append rec1: %v", err)
	}
	if err := w.Sync(); err != nil {
		t.Fatalf("Sync rec1: %v", err)
	}
	// 第二条记录仍在同一块（块 0），携带 syncOffset = rec1 结束偏移（> 48）。
	rec2, _ := EncodeRecord(nil, 11, []Entry{{Kind: keys.KindSet, Key: []byte("b"), Value: []byte("222")}})
	if _, err := w.Append(rec2); err != nil {
		t.Fatalf("Append rec2: %v", err)
	}
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush rec2: %v", err)
	}
	w.Close()

	rf, _ := mem.Open("/000002.wal")
	orig := new(bytes.Buffer)
	orig.ReadFrom(rf)
	rf.Close()

	// 1. 翻转第一条记录（已同步区域）的一个字节 ⇒ 同块内 rec2 的 syncOffset > 48 作证 ⇒ ErrCorruption。
	corrupted := bytes.Clone(orig.Bytes())
	corrupted[50] ^= 0x01
	if _, err := ParseBytes(corrupted, 2, &dbID, true); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("same-block synced corruption err = %v, want ErrCorruption", err)
	}

	// 2. 翻转未同步的 rec2 的最后一个字节（之后没有作证 chunk）⇒ 判为崩溃残尾。
	torn := bytes.Clone(orig.Bytes())
	torn[len(torn)-1] ^= 0xff
	res, err := ParseBytes(torn, 2, &dbID, true)
	if err != nil {
		t.Fatalf("unsynced tail tear returned err = %v, want torn tail", err)
	}
	if !res.HasTornTail || len(res.Records) != 1 || res.TornOffset != int64(HeaderSize+ChunkHeaderSize+len(rec1)) {
		t.Fatalf("unexpected torn tail result: %+v", res)
	}

	// 3. 同一份 torn 文件若作为「非最后 WAL」（isLast=false）⇒ ErrCorruption（INV-6）。
	if _, err := ParseBytes(torn, 2, &dbID, false); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("non-last WAL torn tail err = %v, want ErrCorruption", err)
	}

	// 4. 破坏已同步 WAL 的文件头（X=0），只要后面存在 syncOffset > 0 的合法 chunk，仍应被作证抓出。
	hdrCorrupt := bytes.Clone(orig.Bytes())
	hdrCorrupt[0] ^= 0xff
	if _, err := ParseBytes(hdrCorrupt, 2, &dbID, true); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("corrupted header with synced witness err = %v, want ErrCorruption", err)
	}
}

// TestHeaderValidationOrder 验证 FF §2.1 四步判定顺序。
func TestHeaderValidationOrder(t *testing.T) {
	dbID := testDBID()
	validHdr := EncodeHeader(MagicWAL, 2, dbID)

	// 未来版本（formatVersion=2）即使 checksum 故意破坏，也必须先报 ErrUnsupported。
	future := validHdr
	binary.LittleEndian.PutUint16(future[8:10], 2)
	future[44] ^= 0xff
	if _, err := ParseBytes(future[:], 2, &dbID, true); !errors.Is(err, base.ErrUnsupported) {
		t.Fatalf("future formatVersion err = %v, want ErrUnsupported", err)
	}

	// 校验和正确但 fileNum 不符（文件被改名）⇒ ErrCorruption（I-3）。
	if _, err := ParseBytes(validHdr[:], 99, &dbID, true); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("mismatched fileNum err = %v, want ErrCorruption", err)
	}

	// 校验和正确但 dbID 不符（混入另一个库的 WAL）⇒ ErrCorruption（I-3）。
	otherID := dbID
	otherID[0] ^= 0x55
	if _, err := ParseBytes(validHdr[:], 2, &otherID, true); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("mismatched dbID err = %v, want ErrCorruption", err)
	}

	// 校验和正确但 flags != 0 ⇒ ErrCorruption。
	badFlags := validHdr
	binary.LittleEndian.PutUint16(badFlags[10:12], 1)
	binary.LittleEndian.PutUint32(badFlags[44:48], MaskedCRC32C(badFlags[:44]))
	if _, err := ParseBytes(badFlags[:], 2, &dbID, true); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("non-zero flags err = %v, want ErrCorruption", err)
	}

	// 文件头截断（短于 48B）作为最后 WAL ⇒ 判为 X=0 残尾。
	res, err := ParseBytes(validHdr[:20], 2, nil, true)
	if err != nil || !res.HeaderInvalid || !res.HasTornTail || res.TornOffset != 0 {
		t.Fatalf("truncated header got res=%+v err=%v", res, err)
	}
}

// TestStructuralErrorsAlwaysCorrupt 验证校验和正确但违反结构约束的 chunk 无论位置均报 ErrCorruption。
func TestStructuralErrorsAlwaysCorrupt(t *testing.T) {
	dbID := testDBID()
	baseHash := DeriveBase(dbID, 2)
	hdr := EncodeHeader(MagicWAL, 2, dbID)

	makeRawChunk := func(off int64, ctype ChunkType, syncOff uint64, payload []byte) []byte {
		chunk := make([]byte, ChunkHeaderSize+len(payload))
		binary.LittleEndian.PutUint16(chunk[4:6], uint16(len(payload)))
		chunk[6] = byte(ctype)
		binary.LittleEndian.PutUint32(chunk[7:11], 2)
		binary.LittleEndian.PutUint64(chunk[11:19], syncOff)
		copy(chunk[19:], payload)
		binary.LittleEndian.PutUint32(chunk[0:4], CtxChecksum(chunk[6:], baseHash, uint64(off)))
		return chunk
	}

	validPayload, _ := EncodeRecord(nil, 10, []Entry{{Kind: keys.KindSet, Key: []byte("a"), Value: []byte("1")}})

	// 1. syncOffset > chunk 自身偏移。
	buf1 := append(bytes.Clone(hdr[:]), makeRawChunk(48, ChunkFull, 49, validPayload)...)
	if _, err := ParseBytes(buf1, 2, &dbID, true); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("syncOffset > pos err = %v, want ErrCorruption", err)
	}

	// 2. 不在记录中出现 MIDDLE。
	buf2 := append(bytes.Clone(hdr[:]), makeRawChunk(48, ChunkMiddle, 0, validPayload)...)
	if _, err := ParseBytes(buf2, 2, &dbID, true); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("MIDDLE outside record err = %v, want ErrCorruption", err)
	}

	// 3. FIRST 后紧跟 FULL。
	cFirst := makeRawChunk(48, ChunkFirst, 0, validPayload[:4])
	cFull := makeRawChunk(48+int64(len(cFirst)), ChunkFull, 0, validPayload)
	buf3 := append(append(bytes.Clone(hdr[:]), cFirst...), cFull...)
	if _, err := ParseBytes(buf3, 2, &dbID, true); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("FIRST followed by FULL err = %v, want ErrCorruption", err)
	}

	// 4. 逻辑记录 count = 0 或序号回绕。
	zeroCount := make([]byte, 12)
	binary.LittleEndian.PutUint64(zeroCount[0:8], 10)
	buf4 := append(bytes.Clone(hdr[:]), makeRawChunk(48, ChunkFull, 0, zeroCount)...)
	if _, err := ParseBytes(buf4, 2, &dbID, true); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("count=0 record err = %v, want ErrCorruption", err)
	}

	// 序号越界（防 uint64 回绕：base = SeqMaxUser, count = 2）。
	wrapRec := make([]byte, 12)
	binary.LittleEndian.PutUint64(wrapRec[0:8], keys.SeqMaxUser)
	binary.LittleEndian.PutUint32(wrapRec[8:12], 2)
	if _, err := DecodeRecord(wrapRec); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("seq wrap record err = %v, want ErrCorruption", err)
	}
}

func TestVarintCanonicalAndBounds(t *testing.T) {
	for _, v := range []uint32{0, 1, 127, 128, 16383, 16384, math.MaxUint32} {
		enc := AppendUvarint32(nil, v)
		got, n, err := DecodeUvarint32(enc)
		if err != nil || got != v || n != len(enc) {
			t.Fatalf("roundtrip %d: got=(%d, %d, %v)", v, got, n, err)
		}
	}
	bad32 := [][]byte{
		{},
		{0x80},
		{0x80, 0x00},                         // 非最短
		{0x81, 0x80, 0x00},                   // 非最短
		{0xff, 0xff, 0xff, 0xff, 0x10},       // > 2^32 - 1
		{0x80, 0x80, 0x80, 0x80, 0x80, 0x01}, // 超过 5 字节
	}
	for _, b := range bad32 {
		if _, _, err := DecodeUvarint32(b); !errors.Is(err, base.ErrCorruption) {
			t.Errorf("DecodeUvarint32(%x) err = %v, want ErrCorruption", b, err)
		}
	}
	bad64 := [][]byte{
		{},
		{0x80, 0x00},
		{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x02},
	}
	for _, b := range bad64 {
		if _, _, err := DecodeUvarint64(b); !errors.Is(err, base.ErrCorruption) {
			t.Errorf("DecodeUvarint64(%x) err = %v, want ErrCorruption", b, err)
		}
	}
}

func TestMultiBlockMiddleChunks(t *testing.T) {
	// 构造一条跨 3 个物理块（FIRST + MIDDLE + LAST）的大记录，验证编解码往返。
	dbID := testDBID()
	bigVal := bytes.Repeat([]byte("xyz"), 25000) // 75 KiB
	recs := []Record{
		{BaseSeq: 10, Entries: []Entry{{Kind: keys.KindSet, Key: []byte("big"), Value: bigVal}}},
	}
	raw := encodeWALBytes(t, 5, dbID, recs)
	res, err := ParseBytes(raw, 5, &dbID, true)
	if err != nil {
		t.Fatalf("ParseBytes: %v", err)
	}
	if res.HasTornTail || len(res.Chunks) < 3 {
		t.Fatalf("expected >= 3 chunks (FIRST/MIDDLE/LAST), got %+v", res.Chunks)
	}
	if res.Chunks[0].Type != ChunkFirst || res.Chunks[1].Type != ChunkMiddle || res.Chunks[len(res.Chunks)-1].Type != ChunkLast {
		t.Fatalf("unexpected chunk types: %+v", res.Chunks)
	}
	assertRecordsEqual(t, res.Records, recs)
}

func TestFileNameParsing(t *testing.T) {
	if got := FormatFileName(2); got != "000002.wal" {
		t.Fatalf("FormatFileName(2) = %q", got)
	}
	if got := FormatFileName(1234567); got != "1234567.wal" {
		t.Fatalf("FormatFileName(1234567) = %q", got)
	}
	if n, ok := ParseFileName("000002.wal"); !ok || n != 2 {
		t.Fatalf("ParseFileName(000002.wal) = (%d, %v)", n, ok)
	}
	for _, bad := range []string{"00002.wal", "abc123.wal", "000002.sst", ".DS_Store", "000002.wal.bak"} {
		if _, ok := ParseFileName(bad); ok {
			t.Errorf("ParseFileName(%q) unexpectedly matched", bad)
		}
	}
}
