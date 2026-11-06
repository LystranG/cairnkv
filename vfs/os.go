package vfs

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// osFS 是操作系统文件系统，平台无关的部分写在这里。平台相关的三个函数：
//   - syncData、syncTo：os_linux.go（Linux amd64 / arm64）与 os_generic.go（其他平台）；
//   - lockFile：os_flock.go（darwin、Linux）与 os_nolock.go（其他平台）。
type osFS struct{}

// osFile 包装 *os.File：Read、Write、Sync、Truncate 等直接用 *os.File 的实现，
// 只补上 SyncData 与 SyncTo 两个平台相关的方法。
//
// darwin 上 (*os.File).Sync 已经是 F_FULLFSYNC，不支持时由 Go 运行时回退到 fsync
// （internal/poll/fd_fsync_darwin.go）；目录句柄的 Sync 走同一条路径（DU §7）。
type osFile struct {
	*os.File
	isDir bool // 由 OpenDir 打开：只允许 Sync、Stat、Close
}

// errDirHandle 是目录句柄调用 SyncData、SyncTo 时的错误：目录只能用 Sync 同步（DU §7）。
var errDirHandle = errors.New("directory handle supports only Sync, Stat and Close")

// SyncData 见 File.SyncData。
func (f osFile) SyncData() error {
	if f.isDir {
		return &os.PathError{Op: "sync", Path: f.Name(), Err: errDirHandle}
	}
	return syncData(f.File)
}

// SyncTo 见 File.SyncTo。
func (f osFile) SyncTo(length int64) error {
	if f.isDir {
		return &os.PathError{Op: "sync", Path: f.Name(), Err: errDirHandle}
	}
	if length <= 0 {
		// sync_file_range 的 nbytes = 0 表示「一直到文件尾」，与「前 0 字节」正好相反，所以这里直接返回。
		return nil
	}
	return syncTo(f.File, length)
}

// Stat 见 File.Stat。os.File.Stat 返回 fs.FileInfo，与 os.FileInfo 是同一类型。
func (f osFile) Stat() (os.FileInfo, error) { return f.File.Stat() }

// Create 见 FS.Create。
func (osFS) Create(name string) (File, error) {
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	return osFile{File: f}, nil
}

// Open 见 FS.Open。
func (osFS) Open(name string) (File, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	return osFile{File: f}, nil
}

// OpenReadWrite 见 FS.OpenReadWrite。
func (osFS) OpenReadWrite(name string) (File, error) {
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	return osFile{File: f}, nil
}

// OpenDir 见 FS.OpenDir。目录以 O_RDONLY 打开，Linux 上对它 fsync 即可同步目录项（DU §7）。
func (osFS) OpenDir(name string) (File, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.IsDir() {
		// 对普通文件 fsync 不会同步它所在的目录；在这里拒绝，避免调用方误以为目录已同步。
		_ = f.Close()
		return nil, fmt.Errorf("vfs: OpenDir %s: not a directory", name)
	}
	return osFile{File: f, isDir: true}, nil
}

// Remove 见 FS.Remove。
func (osFS) Remove(name string) error { return os.Remove(name) }

// Rename 见 FS.Rename。
func (osFS) Rename(oldname, newname string) error { return os.Rename(oldname, newname) }

// MkdirAll 见 FS.MkdirAll。
func (osFS) MkdirAll(dir string, perm os.FileMode) error { return os.MkdirAll(dir, perm) }

// Stat 见 FS.Stat。
func (osFS) Stat(name string) (os.FileInfo, error) { return os.Stat(name) }

// List 见 FS.List。os.ReadDir 已按文件名排序。
func (osFS) List(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names, nil
}

// Lock 见 FS.Lock。
func (osFS) Lock(name string) (io.Closer, error) {
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("vfs: lock %s: %w", name, err)
	}
	// flock 的锁属于这次打开（open file description），关闭文件即释放锁。
	return f, nil
}
