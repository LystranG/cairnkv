//go:build darwin || linux

package vfs

import (
	"errors"
	"os"
	"syscall"
)

// lockFile 对 f 加非阻塞的独占 flock（SC-40）。
//
// 选 flock 而不是 fcntl 锁：fcntl 锁属于进程，关闭同一文件的任意 fd 就会释放锁，
// 同一进程重复加锁也检测不到；flock 的锁属于这次打开，同一进程第二次打开再加锁会失败。
func lockFile(f *os.File) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var lockErr error
	if err := rc.Control(func(fd uintptr) {
		for {
			lockErr = syscall.Flock(int(fd), syscall.LOCK_EX|syscall.LOCK_NB)
			if lockErr != syscall.EINTR {
				return
			}
		}
	}); err != nil {
		return err
	}
	if errors.Is(lockErr, syscall.EWOULDBLOCK) {
		return errors.New("already locked (another process, or another handle in this process)")
	}
	return lockErr
}
