//go:build !(darwin || linux)

package vfs

import (
	"errors"
	"os"
)

// lockFile 在 darwin、Linux 以外的平台不受支持：v1 只支持这两个平台（DU §12），
// 这里只为让包能编译（SC-60）。
func lockFile(_ *os.File) error {
	return errors.New("file locking is not supported on this platform")
}
