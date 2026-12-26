package vfs

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand/v2"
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
	OpSyncDir                    // 目录 Sync（OpenDir 句柄的 Sync）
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

// IsCrashPoint 报告该操作种类是否构成崩溃检查器的崩溃点（DU §11.2 + D0）。
func (k OpKind) IsCrashPoint() bool {
	switch k {
	case OpSync, OpSyncData, OpSyncTo, OpSyncDir, OpCreate, OpRemove, OpRename, OpMkdir:
		return true
	default:
		return false
	}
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

// SetCrashHook 安装崩溃点回调：在每次崩溃点操作改变状态之前，MemFS 会先拍下此刻完整的
// ProcessCrash 快照 before 并同步调用 fn(op, before)。传入 nil 可取消钩子。
//
// 回调内可以直接对 before 派生各类崩溃状态，但不得回调原 MemFS（此时仍持有原实例互斥锁）。
func (m *MemFS) SetCrashHook(fn func(op Op, before *MemFS)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hook = fn
}

// recordLocked 在轨迹末尾追加一条操作。调用者持有 m.mu，并且在真正改变状态之前调用，
// 这样轨迹顺序与状态变化顺序一致，崩溃点钩子看到的也是该操作执行前的精确状态。
func (m *MemFS) recordLocked(op Op) {
	if m.hook != nil && op.Kind.IsCrashPoint() {
		before := &MemFS{
			root:  cloneVisible(m.root, map[*memNode]*memNode{}),
			locks: map[*memNode]bool{},
		}
		m.hook(op, before)
	}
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
	// SystemCrash：系统崩溃，只保留已同步的数据和目录项（DU §11.2 第 1 类）。
	// 文件长度取持久长度；没同步的目录操作全都不生效。
	SystemCrash CrashMode = iota
	// ProcessCrash：进程崩溃，已经写进内核的一切都保留（DU §1.3、§11.2 第 5 类）。
	// 「哪些还没同步」也一并保留：对结果再做一次 SystemCrash，等于对原状态直接做 SystemCrash。
	ProcessCrash
	// AllVisibleCrash：保留全部可见数据与目录项，并视为已落盘（DU §11.2 第 2 类）。
	AllVisibleCrash
	// RandomPagesCrash：按 4 KiB 页粒度对未同步字节随机取值（新内容、全零或垃圾），
	// 文件长度取持久长度与可见长度之间的随机值（DU §11.2 第 3 类）。
	RandomPagesCrash
	// RandomDirOpsCrash：未同步的目录操作按原顺序随机生效一个子集，文件未同步字节按页随机取值
	// （DU §11.2 第 4 类）。
	RandomDirOpsCrash
)

const crashPageSize = 4096

// CrashClone 用默认种子 0 构造崩溃并重启后的文件系统。
// 随机类模式（RandomPagesCrash / RandomDirOpsCrash）建议使用 CrashCloneWithSeed 指定种子。
func (m *MemFS) CrashClone(mode CrashMode) *MemFS {
	return m.CrashCloneWithSeed(mode, 0)
}

// CrashCloneWithSeed 返回崩溃并重启后的文件系统：一个新的 MemFS，没有打开的句柄、没有锁、
// 没有钩子、轨迹为空。原实例不受影响，可以继续使用。
func (m *MemFS) CrashCloneWithSeed(mode CrashMode, seed uint64) *MemFS {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := &MemFS{locks: map[*memNode]bool{}}
	switch mode {
	case SystemCrash:
		c.root = cloneDurable(m.root)
	case ProcessCrash:
		c.root = cloneVisible(m.root, map[*memNode]*memNode{})
	case AllVisibleCrash:
		c.root = cloneAllVisibleDurable(m.root)
	case RandomPagesCrash:
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		c.root = cloneRandomPages(m.root, rng)
	case RandomDirOpsCrash:
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		c.root = cloneRandomDirOps(m.root, rng)
	default:
		panic(fmt.Sprintf("vfs: unknown CrashMode %d", mode))
	}
	return c
}

// cloneDurable 只沿持久的目录项复制，并把每个文件的内容取为它的持久内容。
// 结果中一切都是「已同步」的：再崩溃一次也不会丢东西。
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

// cloneAllVisibleDurable 保留全部可见目录项与可见文件内容，全部标记为已同步（第 2 类）。
func cloneAllVisibleDurable(n *memNode) *memNode {
	if !n.isDir {
		return &memNode{data: bytes.Clone(n.data), durable: bytes.Clone(n.data)}
	}
	d := newDirNode()
	for name, child := range n.children {
		cc := cloneAllVisibleDurable(child)
		d.children[name] = cc
		d.durableChildren[name] = cc
	}
	return d
}

// cloneRandomPages 沿已同步目录项复制，每个文件的未同步字节按 4 KiB 页随机取值（第 3 类）。
func cloneRandomPages(n *memNode, rng *rand.Rand) *memNode {
	if !n.isDir {
		b := randomPageBytes(n, rng)
		return &memNode{data: b, durable: bytes.Clone(b)}
	}
	d := newDirNode()
	// 按排序顺序遍历，保证相同 seed 产出完全确定。
	for _, name := range slices.Sorted(maps.Keys(n.durableChildren)) {
		cc := cloneRandomPages(n.durableChildren[name], rng)
		d.children[name] = cc
		d.durableChildren[name] = cc
	}
	return d
}

// cloneRandomDirOps 在 durableChildren 上按原序随机重放未同步目录操作的子集（第 4 类）。
func cloneRandomDirOps(n *memNode, rng *rand.Rand) *memNode {
	if !n.isDir {
		b := randomPageBytes(n, rng)
		return &memNode{data: b, durable: bytes.Clone(b)}
	}
	chosen := maps.Clone(n.durableChildren)
	for _, op := range n.pendingDirOps {
		if rng.IntN(2) == 0 {
			continue
		}
		switch op.kind {
		case OpCreate, OpMkdir:
			chosen[op.name] = op.node
		case OpRemove:
			delete(chosen, op.name)
		case OpRename:
			if cur, ok := chosen[op.name]; ok && cur == op.node {
				delete(chosen, op.name)
				chosen[op.newName] = op.node
			}
		}
	}
	d := newDirNode()
	for _, name := range slices.Sorted(maps.Keys(chosen)) {
		cc := cloneRandomDirOps(chosen[name], rng)
		d.children[name] = cc
		d.durableChildren[name] = cc
	}
	return d
}

// randomPageBytes 构造文件在掉电后的随机内容（DU §1.2）：
//   - 已同步且未改写的字节绝对保持不变；
//   - 文件长度取 [min(len(durable), len(data)), max(len(durable), len(data))] 之间的随机值；
//   - 其余未同步字节按 4 KiB 页粒度各自取「新内容 / 全零 / 随机垃圾」三者之一。
func randomPageBytes(n *memNode, rng *rand.Rand) []byte {
	dur, vis := n.durable, n.data
	if bytes.Equal(dur, vis) {
		return bytes.Clone(dur)
	}
	lo, hi := min(len(dur), len(vis)), max(len(dur), len(vis))
	outLen := lo
	if hi > lo {
		outLen = lo + rng.IntN(hi-lo+1)
	}
	out := make([]byte, outLen)
	for start := 0; start < outLen; start += crashPageSize {
		end := min(start+crashPageSize, outLen)
		choice := rng.IntN(3) // 0=新内容，1=全零，2=任意垃圾
		for i := start; i < end; i++ {
			if i < len(dur) && i < len(vis) && dur[i] == vis[i] {
				out[i] = dur[i]
				continue
			}
			// 截断缩短时 [visLen, durLen) 属于原本已同步但未同步截断的区域，保持原持久字节。
			if i < len(dur) && i >= len(vis) {
				out[i] = dur[i]
				continue
			}
			switch choice {
			case 0:
				if i < len(vis) {
					out[i] = vis[i]
				}
			case 1:
				out[i] = 0
			case 2:
				out[i] = byte(rng.Uint32())
			}
		}
	}
	return out
}

// cloneVisible 深复制可见状态与持久状态，保留「已同步 / 未同步」的区别（含未同步目录操作）。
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
	if len(n.pendingDirOps) > 0 {
		d.pendingDirOps = make([]dirOp, len(n.pendingDirOps))
		for i, op := range n.pendingDirOps {
			copied := op
			if op.node != nil {
				copied.node = cloneVisible(op.node, memo)
			}
			d.pendingDirOps[i] = copied
		}
	}
	return d
}
