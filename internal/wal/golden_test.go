package wal

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
	"github.com/LystranG/cairnkv/vfs"
)

// TestFF90BaseVectors 核对 docs/file-format.md §9.0 的基础向量（独立脚本算出）。
func TestFF90BaseVectors(t *testing.T) {
	if got := CRC32C([]byte("123456789")); got != 0xe3069283 {
		t.Fatalf("crc32c(\"123456789\") = %#x, want 0xe3069283", got)
	}
	if got := MaskedCRC32C([]byte("123456789")); got != 0xc78ab0e5 {
		t.Fatalf("maskedCRC32C(\"123456789\") = %#x, want 0xc78ab0e5", got)
	}
	if got := CRC32C(nil); got != 0x00000000 {
		t.Fatalf("crc32c(\"\") = %#x, want 0", got)
	}
	if got := MaskedCRC32C(nil); got != 0xa282ead8 {
		t.Fatalf("maskedCRC32C(\"\") = %#x, want 0xa282ead8", got)
	}
	if got := Modifier(0x12345678, 48); got != 0x12345648 {
		t.Fatalf("modifier(0x12345678, 48) = %#x, want 0x12345648", got)
	}
	if got := Modifier(0x12345678, (1<<32)+5); got != 0x1234567e {
		t.Fatalf("modifier(0x12345678, 2^32+5) = %#x, want 0x1234567e", got)
	}
	var dbID [16]byte
	for i := range dbID {
		dbID[i] = byte(i)
	}
	if got := DeriveBase(dbID, 2); got != 0x5c9e2bcc {
		t.Fatalf("derive(dbID, 2) = %#x, want 0x5c9e2bcc", got)
	}
	if _, _, err := DecodeUvarint32([]byte{0x80, 0x00}); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("DecodeUvarint32(80 00) err = %v, want ErrCorruption", err)
	}
}

// TestFF91And921GoldenVectors 解析 docs/file-format.md §9.1 和 §9.2.1 中的 ```hex 代码块，
// 断言编码器输出逐字节一致、解码器还原出各字段值（I-5(a)）。
func TestFF91And921GoldenVectors(t *testing.T) {
	docPath := filepath.Join("..", "..", "docs", "file-format.md")
	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read %s: %v", docPath, err)
	}
	blocks := extractHexBlocks(t, string(raw))
	if len(blocks) < 3 {
		t.Fatalf("expected at least 3 hex blocks in %s (§9.1 + §9.2.1 A/B), got %d", docPath, len(blocks))
	}

	var dbID [16]byte
	for i := range dbID {
		dbID[i] = byte(i)
	}

	// §9.1：000002.wal，文件头 + 单 FULL chunk（base=10, Set "a"->"1"）
	t.Run("FF_9_1_single_full_chunk", func(t *testing.T) {
		want := blocks[0]
		got := encodeWALBytes(t, 2, dbID, []Record{
			{BaseSeq: 10, Entries: []Entry{{Kind: keys.KindSet, Key: []byte("a"), Value: []byte("1")}}},
		})
		if !bytes.Equal(got, want) {
			t.Fatalf("encoded bytes mismatch §9.1:\ngot  (%dB): %x\nwant (%dB): %x", len(got), got, len(want), want)
		}
		res, err := ParseBytes(want, 2, &dbID, true)
		if err != nil {
			t.Fatalf("ParseBytes: %v", err)
		}
		if res.HasTornTail || len(res.Records) != 1 || res.Records[0].BaseSeq != 10 {
			t.Fatalf("unexpected decoded result: %+v", res)
		}
		e := res.Records[0].Entries[0]
		if e.Kind != keys.KindSet || string(e.Key) != "a" || string(e.Value) != "1" {
			t.Fatalf("decoded entry = %+v", e)
		}
	})

	// §9.2.1 变体 A：000002.wal，块尾剩 19B 补零，记录 2 在块 1 偏移 0x8000 写 FULL。
	t.Run("FF_9_2_1_variant_A_pad_19", func(t *testing.T) {
		want := blocks[1]
		valP := bytes.Repeat([]byte{'p'}, 32664)
		valV := bytes.Repeat([]byte{'v'}, 128)
		records := []Record{
			{BaseSeq: 10, Entries: []Entry{{Kind: keys.KindSet, Key: []byte("p"), Value: valP}}},
			{BaseSeq: 11, Entries: []Entry{
				{Kind: keys.KindDelete, Key: []byte("d")},
				{Kind: keys.KindSet, Key: []byte("b"), Value: valV},
			}},
		}
		got := encodeWALBytes(t, 2, dbID, records)
		if !bytes.Equal(got, want) {
			t.Fatalf("encoded bytes mismatch §9.2.1 Variant A (got %dB, want %dB)", len(got), len(want))
		}
		res, err := ParseBytes(want, 2, &dbID, true)
		if err != nil {
			t.Fatalf("ParseBytes: %v", err)
		}
		if res.HasTornTail || len(res.Records) != 2 || len(res.Chunks) != 2 {
			t.Fatalf("unexpected result: torn=%v records=%d chunks=%d", res.HasTornTail, len(res.Records), len(res.Chunks))
		}
		if res.Chunks[0].PaddingAfter != 19 || res.Chunks[1].Offset != BlockSize || res.Chunks[1].Type != ChunkFull {
			t.Fatalf("unexpected chunk layout: %+v", res.Chunks)
		}
		assertRecordsEqual(t, res.Records, records)
	})

	// §9.2.1 变体 B：000003.wal，块尾剩 20B，在 0x7fec 写 1B payload 的 FIRST，在 0x8000 写 LAST。
	t.Run("FF_9_2_1_variant_B_split_20", func(t *testing.T) {
		want := blocks[2]
		valP := bytes.Repeat([]byte{'p'}, 32663)
		valV := bytes.Repeat([]byte{'v'}, 128)
		records := []Record{
			{BaseSeq: 10, Entries: []Entry{{Kind: keys.KindSet, Key: []byte("p"), Value: valP}}},
			{BaseSeq: 11, Entries: []Entry{
				{Kind: keys.KindDelete, Key: []byte("d")},
				{Kind: keys.KindSet, Key: []byte("b"), Value: valV},
			}},
		}
		got := encodeWALBytes(t, 3, dbID, records)
		if !bytes.Equal(got, want) {
			t.Fatalf("encoded bytes mismatch §9.2.1 Variant B (got %dB, want %dB)", len(got), len(want))
		}
		res, err := ParseBytes(want, 3, &dbID, true)
		if err != nil {
			t.Fatalf("ParseBytes: %v", err)
		}
		if res.HasTornTail || len(res.Records) != 2 || len(res.Chunks) != 3 {
			t.Fatalf("unexpected result: torn=%v records=%d chunks=%d", res.HasTornTail, len(res.Records), len(res.Chunks))
		}
		if res.Chunks[1].Offset != BlockSize-20 || res.Chunks[1].Type != ChunkFirst || res.Chunks[1].Length != 1 {
			t.Fatalf("unexpected FIRST chunk: %+v", res.Chunks[1])
		}
		if res.Chunks[2].Offset != BlockSize || res.Chunks[2].Type != ChunkLast || res.Chunks[2].Length != 147 {
			t.Fatalf("unexpected LAST chunk: %+v", res.Chunks[2])
		}
		assertRecordsEqual(t, res.Records, records)
	})
}

func encodeWALBytes(t *testing.T, fileNum uint64, dbID [16]byte, records []Record) []byte {
	t.Helper()
	mem := vfs.NewMem()
	f, err := mem.Create("/" + FormatFileName(fileNum))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	w, err := NewWriter(f, fileNum, dbID)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	for _, r := range records {
		payload, err := EncodeRecord(nil, r.BaseSeq, r.Entries)
		if err != nil {
			t.Fatalf("EncodeRecord: %v", err)
		}
		if _, err := w.Append(payload); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	rf, err := mem.Open("/" + FormatFileName(fileNum))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rf.Close()
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(rf); err != nil {
		t.Fatalf("ReadFrom: %v", err)
	}
	return buf.Bytes()
}

func assertRecordsEqual(t *testing.T, got, want []Record) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("record count = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].BaseSeq != want[i].BaseSeq || len(got[i].Entries) != len(want[i].Entries) {
			t.Fatalf("record[%d] header mismatch: got %+v, want %+v", i, got[i], want[i])
		}
		for j := range want[i].Entries {
			ge, we := got[i].Entries[j], want[i].Entries[j]
			if ge.Kind != we.Kind || !bytes.Equal(ge.Key, we.Key) || !bytes.Equal(ge.Value, we.Value) {
				t.Fatalf("record[%d].entry[%d] mismatch", i, j)
			}
		}
	}
}

// extractHexBlocks 从 Markdown 中提取所有 ```hex 代码块并还原成字节切片。
// 支持逐行 "xxxx: aa bb ..." 与大段重复缩写 "start..end: repeat xx"。
func extractHexBlocks(t *testing.T, md string) [][]byte {
	t.Helper()
	var blocks [][]byte
	lines := strings.Split(md, "\n")
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "```hex" {
			continue
		}
		var out []byte
		for i++; i < len(lines) && strings.TrimSpace(lines[i]) != "```"; i++ {
			line := strings.TrimSpace(lines[i])
			if line == "" {
				continue
			}
			colon := strings.IndexByte(line, ':')
			if colon < 0 {
				t.Fatalf("malformed hex line %q", line)
			}
			addrPart := strings.TrimSpace(line[:colon])
			valPart := strings.TrimSpace(line[colon+1:])
			if startHex, endHex, isRange := strings.Cut(addrPart, ".."); isRange {
				startOff, err := strconv.ParseInt(startHex, 16, 64)
				if err != nil {
					t.Fatalf("parse range start %q: %v", startHex, err)
				}
				endOff, err := strconv.ParseInt(endHex, 16, 64)
				if err != nil {
					t.Fatalf("parse range end %q: %v", endHex, err)
				}
				if int64(len(out)) != startOff {
					t.Fatalf("repeat offset mismatch: got %#x, want %#x", len(out), startOff)
				}
				fields := strings.Fields(valPart)
				if len(fields) < 2 || fields[0] != "repeat" {
					t.Fatalf("malformed repeat directive %q", line)
				}
				b, err := strconv.ParseUint(fields[1], 16, 8)
				if err != nil {
					t.Fatalf("parse repeat byte %q: %v", fields[1], err)
				}
				out = append(out, bytes.Repeat([]byte{byte(b)}, int(endOff-startOff))...)
				continue
			}
			off, err := strconv.ParseInt(addrPart, 16, 64)
			if err != nil {
				t.Fatalf("parse offset %q: %v", addrPart, err)
			}
			if int64(len(out)) != off {
				t.Fatalf("offset mismatch at line %q: current len %#x != %#x", line, len(out), off)
			}
			for _, tok := range strings.Fields(valPart) {
				b, err := strconv.ParseUint(tok, 16, 8)
				if err != nil {
					t.Fatalf("parse byte %q: %v", tok, err)
				}
				out = append(out, byte(b))
			}
		}
		blocks = append(blocks, out)
	}
	return blocks
}
