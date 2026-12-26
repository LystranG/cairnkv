package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
	"github.com/LystranG/cairnkv/internal/wal"
	"github.com/LystranG/cairnkv/vfs"
)

func TestDumpWALCleanCrossBlockTornAndCorrupt(t *testing.T) {
	dir := t.TempDir()
	var dbID [16]byte
	for i := range dbID {
		dbID[i] = byte(i)
	}

	// 1. 构造含跨块 chunk（FIRST + LAST）与 Set/Delete 的正常 WAL。
	p := filepath.Join(dir, "000002.wal")
	f, err := vfs.Default().Create(p)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	w, err := wal.NewWriter(f, 2, dbID)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	r1, _ := wal.EncodeRecord(nil, 10, []wal.Entry{{Kind: keys.KindSet, Key: []byte("big"), Value: bytes.Repeat([]byte("a"), 35000)}})
	_, _ = w.Append(r1)
	_ = w.Sync()
	r2, _ := wal.EncodeRecord(nil, 11, []wal.Entry{
		{Kind: keys.KindDelete, Key: []byte("old")},
		{Kind: keys.KindSet, Key: []byte("k"), Value: []byte("v")},
	})
	_, _ = w.Append(r2)
	_ = w.Sync()
	_ = w.Close()

	var out bytes.Buffer
	if err := run([]string{"dump", p}, &out); err != nil {
		t.Fatalf("dump clean WAL: %v", err)
	}
	s := out.String()
	for _, want := range []string{`magic:          "CairnWAL"`, "type=FIRST", "type=LAST", "DELETE", "STATUS: CLEAN"} {
		if !strings.Contains(s, want) {
			t.Errorf("clean dump missing %q:\n%s", want, s)
		}
	}

	// 2. 在文件尾追加残缺字节，验证 dump 准确报告 TORN_TAIL。
	raw, _ := os.ReadFile(p)
	tornPath := filepath.Join(dir, "000003.wal")
	// 复用 fileNum=2 的文件测试残尾（另建目录保持 000002.wal 文件名匹配）。
	dir2 := t.TempDir()
	pTorn := filepath.Join(dir2, "000002.wal")
	if err := os.WriteFile(pTorn, append(bytes.Clone(raw), 0xde, 0xad, 0xbe, 0xef), 0o644); err != nil {
		t.Fatalf("WriteFile torn: %v", err)
	}
	out.Reset()
	if err := run([]string{"dump", pTorn}, &out); err != nil {
		t.Fatalf("dump torn WAL: %v", err)
	}
	if !strings.Contains(out.String(), "TORN_TAIL:") || !strings.Contains(out.String(), "4 bytes discarded") {
		t.Fatalf("torn dump output unexpected:\n%s", out.String())
	}

	// 3. 翻转已同步区域（第 1 条记录）字节，第 2 条记录作证，dump 应返回 ErrCorruption。
	_ = tornPath
	corrupt := bytes.Clone(raw)
	corrupt[52] ^= 0xff
	pCorrupt := filepath.Join(t.TempDir(), "000002.wal")
	if err := os.WriteFile(pCorrupt, corrupt, 0o644); err != nil {
		t.Fatalf("WriteFile corrupt: %v", err)
	}
	out.Reset()
	if err := run([]string{"dump", pCorrupt}, &out); !errors.Is(err, base.ErrCorruption) {
		t.Fatalf("dump corrupt WAL err = %v, want ErrCorruption", err)
	}
}
