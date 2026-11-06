//go:build linux && (amd64 || arm64)

package vfs

import (
	"os"
	"syscall"
)

// syncFileRangeWrite 是 SYNC_FILE_RANGE_WRITE：只发起回写，不等待。
// 有意不带任何 WAIT 标志：带 WAIT 的 sync_file_range 可能推进 errseq、吞掉回写错误，
// 让之后的 fsync「成功」（SC-48）。
const syncFileRangeWrite = 0x2

// syncData 在 Linux 上调用 fdatasync：只同步数据和读回数据所需的元数据（大小），不同步 mtime 等。
func syncData(f *os.File) error {
	return controlFD(f, func(fd int) error { return syscall.Fdatasync(fd) })
}

// syncTo 调用 sync_file_range(fd, 0, length, SYNC_FILE_RANGE_WRITE)。
// 标准库没有包装这个系统调用，这里直接调用，避免为它引入 golang.org/x/sys（SC-60）。
// 只在 amd64 / arm64 上编译：这两种架构的参数顺序是 (fd, offset, nbytes, flags)，
// 32 位平台需要拆分 64 位参数，arm32 还换了参数顺序。
func syncTo(f *os.File, length int64) error {
	return controlFD(f, func(fd int) error {
		_, _, errno := syscall.Syscall6(syscall.SYS_SYNC_FILE_RANGE,
			uintptr(fd), 0, uintptr(length), syncFileRangeWrite, 0, 0)
		if errno != 0 {
			return errno
		}
		return nil
	})
}

// controlFD 在不改变文件阻塞模式的前提下拿到 fd 执行 op（f.Fd() 会把文件切成阻塞模式），
// 遇到 EINTR 时重试，与 (*os.File).Sync 的做法一致。
func controlFD(f *os.File, op func(fd int) error) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var opErr error
	if err := rc.Control(func(fd uintptr) {
		for {
			opErr = op(int(fd))
			if opErr != syscall.EINTR {
				return
			}
		}
	}); err != nil {
		return err
	}
	if opErr != nil {
		return &os.PathError{Op: "sync", Path: f.Name(), Err: opErr}
	}
	return nil
}
