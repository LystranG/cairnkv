package vfs

import (
	"bytes"
	"fmt"
	"slices"
)

// OpKind 是轨迹中操作的种类。只有会改变状态或同步状态的操作才进入轨迹，读操作不进。
type OpKind uint8

const (
	OpCreate   OpKind = iota + 1 // 新建目录项，或截断已有文件（Create；Lock 新建文件时也记）
	OpWrite                      // Write / WriteAt：Offset、Length 有效
	OpTruncate                   // Truncate：Length 为新长度
	OpSync                       // 文件 Sync
	OpSyncData                   // 文件 SyncData
	OpSyncTo                     // SyncTo：Length 有效；不改变持久状态
	OpSyncDir                    // 目录 Sync（OpenDir 句柄的 Sync / SyncData）
	OpMkdir                      // MkdirAll 新建的一级目录
	OpRemove                     // Remove
	OpRename                     // Rename：NewPath 有效
	OpLock                       // Lock 取得锁
	OpUnlock                     // 释放锁
)

// opKindNames 是 OpKind 的可读名字，下标为 OpKind 的值。
var opKindNames = [...]string{
	OpCreate: "Create", OpWrite: "Write", OpTruncate: "Truncate",
	OpSync: "Sync", OpSyncData: "SyncData", OpSyncTo: "SyncTo", OpSyncDir: "SyncDir",
	OpMkdir: "Mkdir", OpRemove: "Remove", OpRename: "Rename", OpLock: "Lock", OpUnlock: "Unlock",
}

// String 返回种类名，例如 "SyncDir"。
func (k OpKind) String() string {
	if int(k) < len(opKindNames) && opKindNames[k] != "" {
		return opKindNames[k]
	}
	return fmt.Sprintf("OpKind(%d)", uint8(k))
}

// Op 是轨迹中的一条操作。它在轨迹切片中的下标就是它的序号。
//
// 路径是规范形式（以 "/" 开头）。经句柄执行的操作记的是句柄打开时的路径。
type Op struct {
	Kind    OpKind // 操作种类
	Path    string // 操作对象的规范路径；OpRename 中为旧名
	NewPath string // 只用于 OpRename
	Offset  int64  // 只用于 OpWrite
	Length  int64  // 用于 OpWrite（写入字节数）、OpTruncate（新长度）、OpSyncTo（提示的长度）
}

// String 返回一行可读描述，例如 "Write /db/000002.wal off=48 len=100"。
func (o Op) String() string {
	switch o.Kind {
	case OpRename:
		return fmt.Sprintf("%s %s -> %s", o.Kind, o.Path, o.NewPath)
	case OpWrite:
		return fmt.Sprintf("%s %s off=%d len=%d", o.Kind, o.Path, o.Offset, o.Length)
	case OpTruncate, OpSyncTo:
		return fmt.Sprintf("%s %s len=%d", o.Kind, o.Path, o.Length)
	default:
		return fmt.Sprintf("%s %s", o.Kind, o.Path)
	}
}

// recordLocked 在轨迹末尾追加一条操作。调用者持有 m.mu，并且在真正改变状态之前调用，
// 这样轨迹顺序与状态变化顺序一致。
func (m *MemFS) recordLocked(op Op) {
	m.trace = append(m.trace, op)
}

// Trace 返回到目前为止的操作轨迹（副本）。
func (m *MemFS) Trace() []Op {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.trace)
}

// CrashMode 选择 CrashClone 构造哪一类崩溃后的状态（DU §11.2）。
type CrashMode uint8

const (
	// SystemCrash：系统崩溃（掉电、内核崩溃），只保留已同步的数据和目录项（DU §11.2 第 1 类）。
	// 文件长度取持久长度；没同步的目录操作全都不生效。
	SystemCrash CrashMode = iota
	// ProcessCrash：进程崩溃，已经写进内核的一切都保留（DU §1.3、§11.2 第 5 类）。
	// 「哪些还没同步」也一并保留：对结果再做一次 SystemCrash，等于对原状态直接做 SystemCrash。
	ProcessCrash
)

// CrashClone 返回崩溃并重启后的文件系统：一个新的 MemFS，没有打开的句柄、没有锁（进程已经死了），
// 轨迹为空。原实例不受影响，可以继续使用。
//
// M1 的崩溃检查器还会加入「未同步的页随机取值」「未同步的目录操作随机生效一部分」两类状态
// （DU §11.2 第 3、4 类）：前者用每个节点的 data 与 durable 逐页挑选，后者用轨迹中
// 某目录最近一次 OpSyncDir 之后的操作在 durableChildren 上按序重放一个子集。
func (m *MemFS) CrashClone(mode CrashMode) *MemFS {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := &MemFS{locks: map[*memNode]bool{}}
	switch mode {
	case SystemCrash:
		c.root = cloneDurable(m.root)
	case ProcessCrash:
		c.root = cloneVisible(m.root, map[*memNode]*memNode{})
	default:
		panic(fmt.Sprintf("vfs: unknown CrashMode %d", mode))
	}
	return c
}

// cloneDurable 只沿持久的目录项复制，并把每个文件的内容取为它的持久内容。
// 结果中一切都是「已同步」的：再崩溃一次也不会丢东西。
//
// 这里体现了两条规则：
//   - 节点只有出现在父目录的 durableChildren 里才会留下。数据已 fsync、目录项没同步的文件会消失；
//     新建目录所在的父目录没同步，整棵子树都会消失（DU D0）。
//   - 留下的文件只有 durable 内容。目录项同步了、数据没 fsync 的文件，长度为 0。
func cloneDurable(n *memNode) *memNode {
	if !n.isDir {
		return &memNode{data: bytes.Clone(n.durable), durable: bytes.Clone(n.durable)}
	}
	d := newDirNode()
	for name, child := range n.durableChildren {
		cc := cloneDurable(child)
		d.children[name] = cc
		d.durableChildren[name] = cc
	}
	return d
}

// cloneVisible 深复制可见状态与持久状态，保留「已同步 / 未同步」的区别。
//
// 同一个节点可能同时被两个名字引用：同目录改名之后、目录同步之前，旧名在 durableChildren 里，
// 新名在 children 里，指向的是同一个节点。memo 保证复制后它们仍指向同一个副本，
// 否则之后对新名的 Sync 不会反映到旧名上。只被打开的句柄引用的节点（已删除的文件）不会被复制。
func cloneVisible(n *memNode, memo map[*memNode]*memNode) *memNode {
	if c, ok := memo[n]; ok {
		return c
	}
	if !n.isDir {
		c := &memNode{data: bytes.Clone(n.data), durable: bytes.Clone(n.durable)}
		memo[n] = c
		return c
	}
	d := newDirNode()
	memo[n] = d
	for name, child := range n.children {
		d.children[name] = cloneVisible(child, memo)
	}
	for name, child := range n.durableChildren {
		d.durableChildren[name] = cloneVisible(child, memo)
	}
	return d
}
