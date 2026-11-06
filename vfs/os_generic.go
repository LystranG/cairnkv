//go:build !(linux && (amd64 || arm64))

package vfs

import "os"

// syncData 在 Linux 以外的平台（以及 32 位 Linux）等同 Sync（DU §1.1）。
// darwin 没有公开的 fdatasync；(*os.File).Sync 在 darwin 上是 F_FULLFSYNC。
func syncData(f *os.File) error {
	return f.Sync()
}

// syncTo 在这些平台上是空操作：SyncTo 本来就不提供任何保证（DU §1.1）。
func syncTo(_ *os.File, _ int64) error {
	return nil
}
