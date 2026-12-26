package vfs

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// MemFS 是内存文件系统，和 os 实现通过同一套一致性测试。它另外记录了此刻掉电后磁盘上会剩下什么，
// 规则都来自 docs/durability.md §1.2：
//
//   - 文件内容属于节点（inode），名字属于目录。节点有两份内容：data 是进程此刻读到的，
//     durable 是最近一次 Sync / SyncData 成功时的内容。
//   - 目录也有两份目录项：children 是此刻可见的，durableChildren 是最近一次目录 Sync 时的。
//   - 目录本身也是父目录里的一个目录项（DU D0）：父目录没同步，新建的目录连同里面的一切都可能消失。
//
// 崩溃后的状态由 CrashClone 构造，操作轨迹由 Trace 返回（mem_crash.go）。
//
// 路径规则：分隔符为 "/"，"db" 与 "/db" 指同一个目录；根目录总是存在。
// 整个 MemFS 用一把互斥锁，每个操作的临界区都很短，轨迹的先后顺序因此有明确定义。
type MemFS struct {
	mu    sync.Mutex
	root  *memNode
	locks map[*memNode]bool // 当前被 Lock 持有的节点
	trace []Op              // 改变状态或同步状态的操作，按发生顺序
	hook  func(op Op, before *MemFS)
}

// dirOp 记录目录上一次 SyncDir 之后尚未同步的目录项变更，供第 4 类崩溃状态按原序随机重放子集（DU §11.2）。
type dirOp struct {
	kind    OpKind
	name    string
	newName string // 仅用于 OpRename
	node    *memNode
}

// memNode 是一个文件或目录节点（相当于 inode）。
//
// 不变量：data 与 durable 从不共享底层数组（Sync 时复制），所以写 data 不会改动 durable。
type memNode struct {
	isDir bool

	// 只用于文件。
	data    []byte // 可见内容：进程此刻读到的
	durable []byte // 最近一次 Sync / SyncData 成功时的内容：系统崩溃后剩下的

	// 只用于目录。
	children        map[string]*memNode // 可见目录项
	durableChildren map[string]*memNode // 最近一次目录 Sync 时的目录项
	pendingDirOps   []dirOp             // 最近一次目录 Sync 之后的目录项操作
}

// newDirNode 返回一个空目录节点。
func newDirNode() *memNode {
	return &memNode{
		isDir:           true,
		children:        map[string]*memNode{},
		durableChildren: map[string]*memNode{},
	}
}

// NewMem 返回一个只有根目录的内存文件系统。
func NewMem() *MemFS {
	return &MemFS{root: newDirNode(), locks: map[*memNode]bool{}}
}

// 内存实现自己的错误。错误文字与 os 实现不同，但「不存在」类错误都可以用 errors.Is(err, fs.ErrNotExist) 判断。
var (
	errNotDir         = errors.New("not a directory")
	errIsDir          = errors.New("is a directory")
	errNotEmpty       = errors.New("directory not empty")
	errInvalidPath    = errors.New("invalid path")
	errCrossDirRename = errors.New("rename across directories is not supported by MemFS (SC-60)")
	errLocked         = errors.New("already locked")
	errReadOnly       = errors.New("file opened read-only")
	errNegative       = errors.New("negative offset or size")
)

// splitPath 把名字规范化为路径分量，根目录返回空切片。"db"、"/db"、"/db/" 都得到 ["db"]；
// 越过根目录的 ".." 停在根目录（与 path.Clean 相同）。
func splitPath(name string) []string {
	clean := path.Clean("/" + filepath.ToSlash(name))
	if clean == "/" {
		return nil
	}
	return strings.Split(clean[1:], "/")
}

// canonical 把路径分量拼回规范形式（以 "/" 开头），用于轨迹与错误信息。
func canonical(parts []string) string {
	return "/" + strings.Join(parts, "/")
}

// walkLocked 沿可见目录项找到 parts 对应的节点。调用者持有 m.mu。
func (m *MemFS) walkLocked(parts []string) (*memNode, error) {
	n := m.root
	for _, p := range parts {
		if !n.isDir {
			return nil, errNotDir
		}
		child, ok := n.children[p]
		if !ok {
			return nil, fs.ErrNotExist
		}
		n = child
	}
	return n, nil
}

// lookupLocked 解析 name，返回节点和规范路径。调用者持有 m.mu。
func (m *MemFS) lookupLocked(op, name string) (*memNode, string, error) {
	parts := splitPath(name)
	n, err := m.walkLocked(parts)
	if err != nil {
		return nil, canonical(parts), &fs.PathError{Op: op, Path: name, Err: err}
	}
	return n, canonical(parts), nil
}

// parentLocked 解析 name 的父目录，返回父目录节点、最后一个分量和规范路径。调用者持有 m.mu。
func (m *MemFS) parentLocked(op, name string) (*memNode, string, string, error) {
	parts := splitPath(name)
	if len(parts) == 0 {
		// 根目录没有父目录，不能被创建、删除或改名
		return nil, "", "/", &fs.PathError{Op: op, Path: name, Err: errInvalidPath}
	}
	dir, err := m.walkLocked(parts[:len(parts)-1])
	if err == nil && !dir.isDir {
		err = errNotDir
	}
	if err != nil {
		return nil, "", canonical(parts), &fs.PathError{Op: op, Path: name, Err: err}
	}
	return dir, parts[len(parts)-1], canonical(parts), nil
}

// Create 见 FS.Create。
//
// 文件已存在时截断的是同一个节点（与 O_TRUNC 相同），目录项不变；
// 节点的 durable 在下一次 Sync 之前保持旧内容，所以崩溃后旧内容还在。
func (m *MemFS) Create(name string) (File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dir, base, cpath, err := m.parentLocked("create", name)
	if err != nil {
		return nil, err
	}
	n, exists := dir.children[base]
	if exists && n.isDir {
		return nil, &fs.PathError{Op: "create", Path: name, Err: errIsDir}
	}
	m.recordLocked(Op{Kind: OpCreate, Path: cpath})
	if exists {
		n.data = n.data[:0]
	} else {
		n = &memNode{}
		dir.children[base] = n // 只改可见目录项；目录 Sync 之前不持久
		dir.pendingDirOps = append(dir.pendingDirOps, dirOp{kind: OpCreate, name: base, node: n})
	}
	return &memFile{fs: m, node: n, path: cpath, writable: true}, nil
}

// Open 见 FS.Open。目录请用 OpenDir 打开。
func (m *MemFS) Open(name string) (File, error) {
	return m.openFile("open", name, false)
}

// OpenReadWrite 见 FS.OpenReadWrite。
func (m *MemFS) OpenReadWrite(name string) (File, error) {
	return m.openFile("open", name, true)
}

// openFile 打开一个已存在的普通文件。打开不改变任何状态，所以不记入轨迹。
func (m *MemFS) openFile(op, name string, writable bool) (File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, cpath, err := m.lookupLocked(op, name)
	if err != nil {
		return nil, err
	}
	if n.isDir {
		return nil, &fs.PathError{Op: op, Path: name, Err: errIsDir}
	}
	return &memFile{fs: m, node: n, path: cpath, writable: writable}, nil
}

// OpenDir 见 FS.OpenDir。
func (m *MemFS) OpenDir(name string) (File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, cpath, err := m.lookupLocked("open", name)
	if err != nil {
		return nil, err
	}
	if !n.isDir {
		return nil, &fs.PathError{Op: "open", Path: name, Err: errNotDir}
	}
	return &memFile{fs: m, node: n, path: cpath}, nil
}

// Remove 见 FS.Remove。
//
// 只删除可见目录项。节点若还在 durableChildren 里，系统崩溃后会「复活」；
// 若还有打开的句柄，句柄照常可读写（Unix 语义：节点仍被句柄引用）。
func (m *MemFS) Remove(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	dir, base, cpath, err := m.parentLocked("remove", name)
	if err != nil {
		return err
	}
	n, ok := dir.children[base]
	if !ok {
		return &fs.PathError{Op: "remove", Path: name, Err: fs.ErrNotExist}
	}
	if n.isDir && len(n.children) > 0 {
		return &fs.PathError{Op: "remove", Path: name, Err: errNotEmpty}
	}
	m.recordLocked(Op{Kind: OpRemove, Path: cpath})
	delete(dir.children, base)
	dir.pendingDirOps = append(dir.pendingDirOps, dirOp{kind: OpRemove, name: base})
	return nil
}

// Rename 见 FS.Rename。只支持同一目录内改名（SC-60）：跨目录改名需要同步两个目录，
// 「单个操作原子生效」在这个模型里无法表达，而引擎只在同一目录内改名（DU R12）。
func (m *MemFS) Rename(oldname, newname string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	oldDir, oldBase, oldPath, err := m.parentLocked("rename", oldname)
	if err != nil {
		return err
	}
	newDir, newBase, newPath, err := m.parentLocked("rename", newname)
	if err != nil {
		return err
	}
	if oldDir != newDir {
		return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: errCrossDirRename}
	}
	n, ok := oldDir.children[oldBase]
	if !ok {
		return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: fs.ErrNotExist}
	}
	if oldBase == newBase {
		return nil // 与 rename(2) 相同：新旧同名时什么也不做
	}
	if target, exists := newDir.children[newBase]; exists {
		// 与 rename(2) 相同：文件不能替换目录（EISDIR），目录也不能替换文件（ENOTDIR）
		if target.isDir {
			return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: errIsDir}
		}
		if n.isDir {
			return &os.LinkError{Op: "rename", Old: oldname, New: newname, Err: errNotDir}
		}
	}
	m.recordLocked(Op{Kind: OpRename, Path: oldPath, NewPath: newPath})
	// 一步完成「新名指向节点、旧名消失」；目标原有的节点只从可见目录项中消失。
	newDir.children[newBase] = n
	delete(oldDir.children, oldBase)
	newDir.pendingDirOps = append(newDir.pendingDirOps, dirOp{kind: OpRename, name: oldBase, newName: newBase, node: n})
	return nil
}

// MkdirAll 见 FS.MkdirAll。每新建一级目录记一条 OpMkdir；perm 被忽略。
// durability: see D0
func (m *MemFS) MkdirAll(dir string, _ os.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	parts := splitPath(dir)
	n := m.root
	for i, p := range parts {
		child, ok := n.children[p]
		if !ok {
			m.recordLocked(Op{Kind: OpMkdir, Path: canonical(parts[:i+1])})
			child = newDirNode()
			n.children[p] = child // 新目录只是父目录里一个未同步的目录项（DU D0）
			n.pendingDirOps = append(n.pendingDirOps, dirOp{kind: OpMkdir, name: p, node: child})
		} else if !child.isDir {
			return &fs.PathError{Op: "mkdir", Path: dir, Err: errNotDir}
		}
		n = child
	}
	return nil
}

// Lock 见 FS.Lock。文件不存在时先创建（记一条 OpCreate），再记一条 OpLock。
func (m *MemFS) Lock(name string) (io.Closer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dir, base, cpath, err := m.parentLocked("lock", name)
	if err != nil {
		return nil, err
	}
	n, exists := dir.children[base]
	if exists && n.isDir {
		return nil, &fs.PathError{Op: "lock", Path: name, Err: errIsDir}
	}
	if exists && m.locks[n] {
		return nil, &fs.PathError{Op: "lock", Path: name, Err: errLocked}
	}
	if !exists {
		m.recordLocked(Op{Kind: OpCreate, Path: cpath})
		n = &memNode{}
		dir.children[base] = n
		dir.pendingDirOps = append(dir.pendingDirOps, dirOp{kind: OpCreate, name: base, node: n})
	}
	m.recordLocked(Op{Kind: OpLock, Path: cpath})
	m.locks[n] = true
	return &memLock{fs: m, node: n, path: cpath}, nil
}

// List 见 FS.List。
func (m *MemFS) List(dir string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, _, err := m.lookupLocked("readdir", dir)
	if err != nil {
		return nil, err
	}
	if !n.isDir {
		return nil, &fs.PathError{Op: "readdir", Path: dir, Err: errNotDir}
	}
	return slices.Sorted(maps.Keys(n.children)), nil
}

// Stat 见 FS.Stat。
func (m *MemFS) Stat(name string) (os.FileInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, cpath, err := m.lookupLocked("stat", name)
	if err != nil {
		return nil, err
	}
	return n.infoLocked(path.Base(cpath)), nil
}

// infoLocked 生成节点的文件信息。调用者持有 MemFS.mu。
func (n *memNode) infoLocked(name string) os.FileInfo {
	return memFileInfo{name: name, size: int64(len(n.data)), isDir: n.isDir}
}

// memLock 是 Lock 的返回值；Close 释放锁。
type memLock struct {
	fs     *MemFS
	node   *memNode
	path   string
	closed bool
}

// Close 释放锁，记一条 OpUnlock。
func (l *memLock) Close() error {
	l.fs.mu.Lock()
	defer l.fs.mu.Unlock()
	if l.closed {
		return &fs.PathError{Op: "unlock", Path: l.path, Err: fs.ErrClosed}
	}
	l.closed = true
	l.fs.recordLocked(Op{Kind: OpUnlock, Path: l.path})
	delete(l.fs.locks, l.node)
	return nil
}

// memFile 是 MemFS 的文件或目录句柄。全部字段由 fs.mu 保护。
type memFile struct {
	fs       *MemFS
	node     *memNode
	path     string // 打开时的规范路径，用于轨迹与错误信息；文件之后被改名也不更新
	writable bool   // Create、OpenReadWrite 打开的句柄可写；Open、OpenDir 打开的不可写
	pos      int64  // Read / Write 的当前偏移
	closed   bool
}

// checkLocked 检查句柄是否可以执行 op；write 表示需要写权限。调用者持有 fs.mu。
func (f *memFile) checkLocked(op string, write bool) error {
	switch {
	case f.closed:
		return &fs.PathError{Op: op, Path: f.path, Err: fs.ErrClosed}
	case f.node.isDir:
		return &fs.PathError{Op: op, Path: f.path, Err: errIsDir}
	case write && !f.writable:
		return &fs.PathError{Op: op, Path: f.path, Err: errReadOnly}
	}
	return nil
}

// Read 见 io.Reader。
func (f *memFile) Read(p []byte) (int, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	if err := f.checkLocked("read", false); err != nil {
		return 0, err
	}
	n, err := f.readAtLocked(p, f.pos)
	f.pos += int64(n)
	if n > 0 {
		return n, nil // io.Reader 允许读到一部分时返回 nil，下一次再报 io.EOF
	}
	return n, err
}

// ReadAt 见 io.ReaderAt：读不满 len(p) 时返回 io.EOF。
func (f *memFile) ReadAt(p []byte, off int64) (int, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	if err := f.checkLocked("read", false); err != nil {
		return 0, err
	}
	if off < 0 {
		return 0, &fs.PathError{Op: "read", Path: f.path, Err: errNegative}
	}
	return f.readAtLocked(p, off)
}

// readAtLocked 从可见内容 data 读取。调用者持有 fs.mu。
func (f *memFile) readAtLocked(p []byte, off int64) (int, error) {
	data := f.node.data
	if off >= int64(len(data)) {
		return 0, io.EOF
	}
	n := copy(p, data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// Write 见 io.Writer。
func (f *memFile) Write(p []byte) (int, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	if err := f.checkLocked("write", true); err != nil {
		return 0, err
	}
	f.writeAtLocked(p, f.pos)
	f.pos += int64(len(p))
	return len(p), nil
}

// WriteAt 见 io.WriterAt。
func (f *memFile) WriteAt(p []byte, off int64) (int, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	if err := f.checkLocked("write", true); err != nil {
		return 0, err
	}
	if off < 0 {
		return 0, &fs.PathError{Op: "write", Path: f.path, Err: errNegative}
	}
	f.writeAtLocked(p, off)
	return len(p), nil
}

// writeAtLocked 只改可见内容 data；写到文件尾之外时，中间的空洞补零。调用者持有 fs.mu。
func (f *memFile) writeAtLocked(p []byte, off int64) {
	f.fs.recordLocked(Op{Kind: OpWrite, Path: f.path, Offset: off, Length: int64(len(p))})
	n := f.node
	if end := off + int64(len(p)); end > int64(len(n.data)) {
		n.data = append(n.data, make([]byte, end-int64(len(n.data)))...)
	}
	copy(n.data[off:], p)
}

// Truncate 见 File.Truncate：只改可见内容，下一次 Sync 之前不持久。
func (f *memFile) Truncate(size int64) error {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	if err := f.checkLocked("truncate", true); err != nil {
		return err
	}
	if size < 0 {
		return &fs.PathError{Op: "truncate", Path: f.path, Err: errNegative}
	}
	f.fs.recordLocked(Op{Kind: OpTruncate, Path: f.path, Length: size})
	n := f.node
	if size <= int64(len(n.data)) {
		n.data = n.data[:size]
	} else {
		n.data = append(n.data, make([]byte, size-int64(len(n.data)))...)
	}
	return nil
}

// Sync 见 File.Sync。对文件：durable = data；对目录（OpenDir 打开）：durableChildren = children。
func (f *memFile) Sync() error {
	return f.sync(OpSync)
}

// SyncData 见 File.SyncData。模型中与 Sync 相同：DU §1.1 规定 SyncData 也使大小持久。
// 目录句柄只能用 Sync 同步（见 File 的注释）。
func (f *memFile) SyncData() error {
	f.fs.mu.Lock()
	isDir := f.node.isDir
	f.fs.mu.Unlock()
	if isDir {
		return &fs.PathError{Op: "sync", Path: f.path, Err: errIsDir}
	}
	return f.sync(OpSyncData)
}

// sync 实现 Sync 与 SyncData；kind 只影响轨迹里记录的种类。
func (f *memFile) sync(kind OpKind) error {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	if f.closed {
		return &fs.PathError{Op: "sync", Path: f.path, Err: fs.ErrClosed}
	}
	n := f.node
	if n.isDir {
		f.fs.recordLocked(Op{Kind: OpSyncDir, Path: f.path})
		// 复制的是「名字 → 节点」的映射，不复制节点：子节点的内容由它们各自的 Sync 负责。
		n.durableChildren = maps.Clone(n.children)
		n.pendingDirOps = nil
		return nil
	}
	f.fs.recordLocked(Op{Kind: kind, Path: f.path})
	n.durable = bytes.Clone(n.data) // 复制，维持 data 与 durable 不共享底层数组的不变量
	return nil
}

// SyncTo 见 File.SyncTo：只记入轨迹，不改变持久状态，因为 SyncTo 本来就不提供任何保证。
func (f *memFile) SyncTo(length int64) error {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	if err := f.checkLocked("sync", false); err != nil {
		return err
	}
	if length <= 0 {
		return nil // 与 os 实现一致：什么也不做
	}
	f.fs.recordLocked(Op{Kind: OpSyncTo, Path: f.path, Length: length})
	return nil
}

// Stat 见 File.Stat。
func (f *memFile) Stat() (os.FileInfo, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	if f.closed {
		return nil, &fs.PathError{Op: "stat", Path: f.path, Err: fs.ErrClosed}
	}
	return f.node.infoLocked(path.Base(f.path)), nil
}

// Close 见 io.Closer。关闭不改变持久状态（没有 Sync 的数据仍然没同步），所以不记入轨迹。
func (f *memFile) Close() error {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	if f.closed {
		return &fs.PathError{Op: "close", Path: f.path, Err: fs.ErrClosed}
	}
	f.closed = true
	return nil
}

// memFileInfo 实现 os.FileInfo。ModTime 恒为零值，保证测试结果确定。
type memFileInfo struct {
	name  string
	size  int64
	isDir bool
}

// Name 返回路径的最后一个分量。
func (i memFileInfo) Name() string { return i.name }

// Size 返回可见长度。
func (i memFileInfo) Size() int64 { return i.size }

// IsDir 报告是否为目录。
func (i memFileInfo) IsDir() bool { return i.isDir }

// ModTime 恒为零值。
func (i memFileInfo) ModTime() time.Time { return time.Time{} }

// Sys 恒为 nil。
func (i memFileInfo) Sys() any { return nil }

// Mode 返回文件模式：目录为 ModeDir|0755，文件为 0644。
func (i memFileInfo) Mode() os.FileMode {
	if i.isDir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
