package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/LystranG/cairnkv/internal/keys"
	"github.com/LystranG/cairnkv/internal/wal"
)

func run(args []string, out io.Writer) error {
	if len(args) < 1 {
		return errors.New("usage: cairnkv-cli dump <wal-file>")
	}
	switch args[0] {
	case "dump":
		if len(args) != 2 {
			return errors.New("usage: cairnkv-cli dump <wal-file>")
		}
		return dumpWAL(args[1], out)
	default:
		return fmt.Errorf("unknown subcommand %q (supported: dump)", args[0])
	}
}

func dumpWAL(filePath string, out io.Writer) error {
	baseName := filepath.Base(filePath)
	fileNum, ok := wal.ParseFileName(baseName)
	if !ok {
		return fmt.Errorf("file %q does not match WAL pattern ^\\d{6,}\\.wal$", baseName)
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}

	// 按 isLast=true 解析，便于区分合法残尾与已同步区损坏。
	res, parseErr := wal.ParseBytes(data, fileNum, nil, true)
	fmt.Fprintf(out, "=== WAL %s (%d bytes, fileNum=%d) ===\n", baseName, len(data), fileNum)
	if parseErr != nil {
		fmt.Fprintf(out, "STATUS: CORRUPTION / ERROR: %v\n", parseErr)
		return parseErr
	}

	if res.HeaderInvalid {
		fmt.Fprintf(out, "HEADER: INVALID (torn tail at offset %d, %d bytes: %s)\n",
			res.TornOffset, res.TornBytes, res.TornReason)
		return nil
	}

	h := res.Header
	fmt.Fprintf(out, "HEADER:\n")
	fmt.Fprintf(out, "  magic:          %q\n", string(h.Magic[:]))
	fmt.Fprintf(out, "  formatVersion:  %d\n", h.FormatVersion)
	fmt.Fprintf(out, "  flags:          %d\n", h.Flags)
	fmt.Fprintf(out, "  blockSize:      %d\n", h.BlockSize)
	fmt.Fprintf(out, "  fileNum:        %d\n", h.FileNum)
	fmt.Fprintf(out, "  dbID:           %s\n", hex.EncodeToString(h.DBID[:]))
	fmt.Fprintf(out, "  headerChecksum: 0x%08x\n", h.Checksum)

	fmt.Fprintf(out, "CHUNKS (%d):\n", len(res.Chunks))
	for i, c := range res.Chunks {
		padNote := ""
		if c.PaddingAfter > 0 {
			padNote = fmt.Sprintf(" +pad=%dB", c.PaddingAfter)
		}
		fmt.Fprintf(out, "  [%d] off=0x%04x len=%d type=%-6s logNum=%d syncOffset=%d crc=0x%08x%s\n",
			i, c.Offset, c.Length, c.Type, c.LogNum, c.SyncOffset, c.Checksum, padNote)
	}

	fmt.Fprintf(out, "RECORDS (%d):\n", len(res.Records))
	for i, r := range res.Records {
		fmt.Fprintf(out, "  [%d] baseSeq=%d count=%d\n", i, r.BaseSeq, len(r.Entries))
		for j, e := range r.Entries {
			seq := r.BaseSeq + uint64(j)
			if e.Kind == keys.KindSet {
				fmt.Fprintf(out, "      seq=%d SET    key=%q val=%s\n", seq, previewBytes(e.Key), previewValue(e.Value))
			} else {
				fmt.Fprintf(out, "      seq=%d DELETE key=%q\n", seq, previewBytes(e.Key))
			}
		}
	}

	if res.HasTornTail {
		fmt.Fprintf(out, "TORN_TAIL: offset=0x%04x (%d bytes discarded: %s)\n",
			res.TornOffset, res.TornBytes, res.TornReason)
	} else {
		fmt.Fprintf(out, "STATUS: CLEAN\n")
	}
	return nil
}

func previewBytes(b []byte) string {
	if len(b) <= 32 {
		return string(b)
	}
	return fmt.Sprintf("%s...(%dB)", string(b[:32]), len(b))
}

func previewValue(b []byte) string {
	if len(b) <= 32 {
		return fmt.Sprintf("%q (%dB)", string(b), len(b))
	}
	return fmt.Sprintf("%q... (%dB)", string(b[:32]), len(b))
}
