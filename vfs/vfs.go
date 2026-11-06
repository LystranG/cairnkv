// Package vfs 是 CairnKV 的文件系统抽象：引擎的全部文件操作都经过它（SC-04）。
//
// 本包是公开包，稳定性为实验级：Options.VFS 可以注入其他实现，用于测试、示例和故障注入。
// 包内有两种实现：
//   - Default()：操作系统文件系统，平台差异见 os*.go；
//   - NewMem()：内存文件系统，区分「已同步」与「未同步」的数据和目录项，并记录操作轨迹，
//     用于构造崩溃后的状态（mem.go、mem_crash.go）。
//
// 持久化语义（docs/durability.md §1.1）：
//   - File.Sync：文件的全部数据与元数据（含大小）已持久；
//   - File.SyncData：全部数据，以及读回它们所需的元数据（大小）已持久；
//   - File.SyncTo：只是提示内核开始回写，不提供任何保证；
//   - OpenDir(d) + Sync：目录 d 中此前完成的创建、删除、改名都已持久。
//
// 不变量：本包不引用本模块的任何 internal 包（test/arch 检查），所以只返回标准库风格的错误
// （例如 errors.Is(err, fs.ErrNotExist)），不返回 ErrCorruption 一类的引擎错误。
package vfs

import (
	"io"
	"os"
)

// File 是打开的文件或目录句柄。
//
// 用 OpenDir 打开的目录句柄只能调用 Sync、Stat 和 Close，其他方法返回错误。
type File interface {
	io.Reader
	io.ReaderAt
	io.Writer
	io.WriterAt
	io.Closer

	// Stat 返回文件信息，其中 Size 是当前可见的长度。
	Stat() (os.FileInfo, error)
	// Sync 使文件的全部数据与元数据（含大小）持久。darwin 上为 F_FULLFSYNC。
	// 返回错误后，文件的持久内容就未知了，引擎必须毒化（DU §1.4、PS-1）。
	Sync() error
	// SyncData 使全部数据及读回它们所需的元数据（大小）持久。Linux 为 fdatasync，其他平台等同 Sync。
	SyncData() error
	// SyncTo 提示内核开始回写前 length 字节，不等待、不提供任何保证，不能作为确认点或提交点。
	// Linux 为 sync_file_range(SYNC_FILE_RANGE_WRITE)，其他平台为空操作。length ≤ 0 时什么也不做。
	// 它返回错误时引擎照样毒化（SC-48）。
	SyncTo(length int64) error
	// Truncate 把文件长度改为 size；加长部分补零。改动在下一次 Sync 之前不持久。
	Truncate(size int64) error
}

// FS 是文件系统抽象。名字按所在平台的路径规则解释。
type FS interface {
	// Create 以读写方式打开文件：不存在则创建，存在则截断为空。新目录项在目录 Sync 之前不持久。
	Create(name string) (File, error)
	// Open 以只读方式打开已存在的文件。
	Open(name string) (File, error)
	// OpenReadWrite 以读写方式打开已存在的文件，不截断（SC-60；M1 用它截断 WAL 的残尾）。
	OpenReadWrite(name string) (File, error)
	// OpenDir 打开目录，只为调用 Sync。目录同步的辅助函数见 SyncDir。
	OpenDir(name string) (File, error)
	// Remove 删除文件或空目录。改动在目录 Sync 之前不持久。
	Remove(name string) error
	// Rename 改名；目标已存在时原子地替换它。改动在目录 Sync 之前不持久。
	Rename(oldname, newname string) error
	// MkdirAll 创建目录及其缺失的祖先目录；已存在时什么也不做。
	// 新建的目录也是父目录里的一个目录项，父目录 Sync 之前同样不持久（DU D0）。
	MkdirAll(dir string, perm os.FileMode) error
	// Lock 取得 name 的独占锁（flock，非阻塞）：文件不存在就创建，不 fsync。
	// 锁已被占用时立即返回错误，同一进程重复加锁也会失败。关闭返回值即释放锁。
	Lock(name string) (io.Closer, error)
	// List 返回目录中的名字（不含路径），按字节序排序。
	List(dir string) ([]string, error)
	// Stat 返回文件或目录的信息。
	Stat(name string) (os.FileInfo, error)
}

// SyncDir 使目录 dir 中此前完成的创建、删除、改名持久：OpenDir + Sync + Close。
// OpenDir 失败等同于目录 Sync 失败（DU §7）。
func SyncDir(fs FS, dir string) error {
	d, err := fs.OpenDir(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close() // Sync 的错误更重要；Close 的错误在这里不再有额外信息
		return err
	}
	return d.Close()
}

// Default 返回操作系统文件系统。Options.VFS 为 nil 时使用它。
// 用函数而不是包级变量，避免全局可变状态（SC-60）。
func Default() FS {
	return osFS{}
}
