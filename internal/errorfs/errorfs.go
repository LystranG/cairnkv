package errorfs

import (
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/LystranG/cairnkv/vfs"
)

// ErrInjected 是故障注入器默认使用的错误。调用方也可以注入任意自定义错误。
var ErrInjected = errors.New("errorfs: injected error")

// OpKind 标识一次 vfs 调用的操作种类。
type OpKind uint8

const (
	OpCreate OpKind = iota + 1
	OpOpen
	OpOpenReadWrite
	OpOpenDir
	OpRemove
	OpRename
	OpMkdirAll
	OpLock
	OpList
	OpStat
	OpRead
	OpReadAt
	OpWrite
	OpWriteAt
	OpTruncate
	OpSync
	OpSyncData
	OpSyncTo
	OpFileStat
	OpClose
)

// Op 描述一次待拦截的 vfs 操作。
type Op struct {
	Kind    OpKind
	Path    string
	NewPath string // 仅 OpRename 有效
	Offset  int64  // 仅 OpReadAt / OpWriteAt 有效
	Length  int64  // OpRead/Write/Truncate/SyncTo 有效
}

// Injector 决定某次 vfs 操作是否失败。实现必须并发安全。
type Injector interface {
	MaybeError(op Op) error
}

// InjectorFunc 把函数适配为 Injector。
type InjectorFunc func(op Op) error

// MaybeError 调用底层函数。
func (f InjectorFunc) MaybeError(op Op) error { return f(op) }

// Predicate 判断操作是否命中注入条件。
type Predicate func(op Op) bool

// When 仅在 pred(op) 为真时才调用内层注入器。
func When(pred Predicate, inj Injector) Injector {
	return InjectorFunc(func(op Op) error {
		if pred(op) {
			return inj.MaybeError(op)
		}
		return nil
	})
}

// Any 依次询问多个注入器，返回第一个非 nil 错误。
func Any(injectors ...Injector) Injector {
	return InjectorFunc(func(op Op) error {
		for _, inj := range injectors {
			if inj == nil {
				continue
			}
			if err := inj.MaybeError(op); err != nil {
				return err
			}
		}
		return nil
	})
}

// OnIndex 在第 n 次（0-based）调用时返回 err，其余返回 nil。
func OnIndex(n int64, err error) Injector {
	var count atomic.Int64
	if err == nil {
		err = ErrInjected
	}
	return InjectorFunc(func(Op) error {
		if count.Add(1)-1 == n {
			return err
		}
		return nil
	})
}

// AfterIndex 从第 n 次（0-based）起每次都返回 err。
func AfterIndex(n int64, err error) Injector {
	var count atomic.Int64
	if err == nil {
		err = ErrInjected
	}
	return InjectorFunc(func(Op) error {
		if count.Add(1)-1 >= n {
			return err
		}
		return nil
	})
}

// Toggle 是一个可动态开关的注入器，便于测试在任意时刻开启或关闭故障。
type Toggle struct {
	on  atomic.Bool
	err error
}

// NewToggle 创建一个初始关闭的 Toggle；err 为 nil 时使用 ErrInjected。
func NewToggle(err error) *Toggle {
	if err == nil {
		err = ErrInjected
	}
	return &Toggle{err: err}
}

// On 打开开关，后续命中的调用返回错误。
func (t *Toggle) On() { t.on.Store(true) }

// Off 关闭开关。
func (t *Toggle) Off() { t.on.Store(false) }

// MaybeError 在开关打开时返回错误。
func (t *Toggle) MaybeError(Op) error {
	if t.on.Load() {
		return t.err
	}
	return nil
}

// Randomly 以概率 p（使用固定种子确定的伪随机序列）注入 err。
func Randomly(p float64, seed uint64, err error) Injector {
	if err == nil {
		err = ErrInjected
	}
	var mu sync.Mutex
	state := seed
	if state == 0 {
		state = 0x9e3779b97f4a7c15
	}
	return InjectorFunc(func(Op) error {
		mu.Lock()
		// xorshift64*：零外部依赖且确定可复现。
		state ^= state >> 12
		state ^= state << 25
		state ^= state >> 27
		v := state * 0x2545F4914F6CDD1D
		mu.Unlock()
		frac := float64(v>>11) / float64(uint64(1)<<53)
		if frac < p {
			return err
		}
		return nil
	})
}

// OpKindIn 匹配属于给定种类的操作。
func OpKindIn(kinds ...OpKind) Predicate {
	set := make(map[OpKind]struct{}, len(kinds))
	for _, k := range kinds {
		set[k] = struct{}{}
	}
	return func(op Op) bool {
		_, ok := set[op.Kind]
		return ok
	}
}

// PathMatch 用 path.Match 匹配完整规范路径或文件名（basename）。
func PathMatch(pattern string) Predicate {
	return func(op Op) bool {
		slash := filepath.ToSlash(op.Path)
		if ok, _ := path.Match(pattern, slash); ok {
			return true
		}
		ok, _ := path.Match(pattern, path.Base(slash))
		return ok
	}
}

// Writes 匹配会修改文件或目录状态的操作。
func Writes() Predicate {
	return OpKindIn(OpCreate, OpWrite, OpWriteAt, OpTruncate, OpRemove, OpRename, OpMkdirAll)
}

// Reads 匹配读操作。
func Reads() Predicate {
	return OpKindIn(OpOpen, OpRead, OpReadAt, OpList, OpStat, OpFileStat)
}

// Syncs 匹配同步类操作（含 OpenDir，见 DU §7）。
func Syncs() Predicate {
	return OpKindIn(OpSync, OpSyncData, OpSyncTo, OpOpenDir)
}

// And 要求全部谓词同时成立。
func And(preds ...Predicate) Predicate {
	return func(op Op) bool {
		for _, p := range preds {
			if !p(op) {
				return false
			}
		}
		return true
	}
}

// Or 要求至少一个谓词成立。
func Or(preds ...Predicate) Predicate {
	return func(op Op) bool {
		for _, p := range preds {
			if p(op) {
				return true
			}
		}
		return false
	}
}

// Not 对谓词取反。
func Not(pred Predicate) Predicate {
	return func(op Op) bool { return !pred(op) }
}

// Wrap 用故障注入器包装底层 vfs.FS。inj 为 nil 时直接透传。
func Wrap(base vfs.FS, inj Injector) vfs.FS {
	return &errorFS{base: base, inj: inj}
}

type errorFS struct {
	base vfs.FS
	inj  Injector
}

func (e *errorFS) maybe(op Op) error {
	if e.inj == nil {
		return nil
	}
	return e.inj.MaybeError(op)
}

func (e *errorFS) Create(name string) (vfs.File, error) {
	if err := e.maybe(Op{Kind: OpCreate, Path: name}); err != nil {
		return nil, err
	}
	f, err := e.base.Create(name)
	if err != nil {
		return nil, err
	}
	return &errorFile{fs: e, file: f, path: name}, nil
}

func (e *errorFS) Open(name string) (vfs.File, error) {
	if err := e.maybe(Op{Kind: OpOpen, Path: name}); err != nil {
		return nil, err
	}
	f, err := e.base.Open(name)
	if err != nil {
		return nil, err
	}
	return &errorFile{fs: e, file: f, path: name}, nil
}

func (e *errorFS) OpenReadWrite(name string) (vfs.File, error) {
	if err := e.maybe(Op{Kind: OpOpenReadWrite, Path: name}); err != nil {
		return nil, err
	}
	f, err := e.base.OpenReadWrite(name)
	if err != nil {
		return nil, err
	}
	return &errorFile{fs: e, file: f, path: name}, nil
}

func (e *errorFS) OpenDir(name string) (vfs.File, error) {
	if err := e.maybe(Op{Kind: OpOpenDir, Path: name}); err != nil {
		return nil, err
	}
	f, err := e.base.OpenDir(name)
	if err != nil {
		return nil, err
	}
	return &errorFile{fs: e, file: f, path: name}, nil
}

func (e *errorFS) Remove(name string) error {
	if err := e.maybe(Op{Kind: OpRemove, Path: name}); err != nil {
		return err
	}
	return e.base.Remove(name)
}

func (e *errorFS) Rename(oldname, newname string) error {
	if err := e.maybe(Op{Kind: OpRename, Path: oldname, NewPath: newname}); err != nil {
		return err
	}
	return e.base.Rename(oldname, newname)
}

func (e *errorFS) MkdirAll(dir string, perm os.FileMode) error {
	if err := e.maybe(Op{Kind: OpMkdirAll, Path: dir}); err != nil {
		return err
	}
	return e.base.MkdirAll(dir, perm)
}

func (e *errorFS) Lock(name string) (io.Closer, error) {
	if err := e.maybe(Op{Kind: OpLock, Path: name}); err != nil {
		return nil, err
	}
	return e.base.Lock(name)
}

func (e *errorFS) List(dir string) ([]string, error) {
	if err := e.maybe(Op{Kind: OpList, Path: dir}); err != nil {
		return nil, err
	}
	return e.base.List(dir)
}

func (e *errorFS) Stat(name string) (os.FileInfo, error) {
	if err := e.maybe(Op{Kind: OpStat, Path: name}); err != nil {
		return nil, err
	}
	return e.base.Stat(name)
}

type errorFile struct {
	fs   *errorFS
	file vfs.File
	path string
}

func (f *errorFile) Read(p []byte) (int, error) {
	if err := f.fs.maybe(Op{Kind: OpRead, Path: f.path, Length: int64(len(p))}); err != nil {
		return 0, err
	}
	return f.file.Read(p)
}

func (f *errorFile) ReadAt(p []byte, off int64) (int, error) {
	if err := f.fs.maybe(Op{Kind: OpReadAt, Path: f.path, Offset: off, Length: int64(len(p))}); err != nil {
		return 0, err
	}
	return f.file.ReadAt(p, off)
}

func (f *errorFile) Write(p []byte) (int, error) {
	if err := f.fs.maybe(Op{Kind: OpWrite, Path: f.path, Length: int64(len(p))}); err != nil {
		return 0, err
	}
	return f.file.Write(p)
}

func (f *errorFile) WriteAt(p []byte, off int64) (int, error) {
	if err := f.fs.maybe(Op{Kind: OpWriteAt, Path: f.path, Offset: off, Length: int64(len(p))}); err != nil {
		return 0, err
	}
	return f.file.WriteAt(p, off)
}

func (f *errorFile) Close() error {
	// 即使注入 Close 错误也先关闭底层句柄，避免测试泄漏 fd 或锁。
	closeErr := f.file.Close()
	if err := f.fs.maybe(Op{Kind: OpClose, Path: f.path}); err != nil {
		return err
	}
	return closeErr
}

func (f *errorFile) Stat() (os.FileInfo, error) {
	if err := f.fs.maybe(Op{Kind: OpFileStat, Path: f.path}); err != nil {
		return nil, err
	}
	return f.file.Stat()
}

func (f *errorFile) Sync() error {
	if err := f.fs.maybe(Op{Kind: OpSync, Path: f.path}); err != nil {
		return err
	}
	return f.file.Sync()
}

func (f *errorFile) SyncData() error {
	if err := f.fs.maybe(Op{Kind: OpSyncData, Path: f.path}); err != nil {
		return err
	}
	return f.file.SyncData()
}

func (f *errorFile) SyncTo(length int64) error {
	if err := f.fs.maybe(Op{Kind: OpSyncTo, Path: f.path, Length: length}); err != nil {
		return err
	}
	return f.file.SyncTo(length)
}

func (f *errorFile) Truncate(size int64) error {
	if err := f.fs.maybe(Op{Kind: OpTruncate, Path: f.path, Length: size}); err != nil {
		return err
	}
	return f.file.Truncate(size)
}
