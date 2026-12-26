package wal

import (
	"testing"
)

// FuzzParseBytes 对 WAL 字节解析器执行模糊测试，验证任意输入都不会 panic 或越界。
func FuzzParseBytes(f *testing.F) {
	dbID := testDBID()
	hdr := EncodeHeader(MagicWAL, 2, dbID)
	f.Add(hdr[:], true)
	f.Add(hdr[:], false)
	f.Add([]byte{}, true)
	f.Add([]byte{0, 1, 2, 3}, true)

	f.Fuzz(func(t *testing.T, data []byte, isLast bool) {
		_, _ = ParseBytes(data, 2, &dbID, isLast)
		_, _ = DecodeRecord(data)
	})
}
