package vfs

import (
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
)

// dirMark 是 snapshot 中目录的取值，用来与文件内容区分。
const dirMark = "<dir>"

// snapshot 把文件系统的可见状态展开成「路径 → 内容」，目录的取值为 dirMark，根目录不列出。
// 期望值都是手写的，这样每个测试读起来就是一张「崩溃后剩下什么」的表。
func snapshot(t *testing.T, m *MemFS) map[string]string {
	t.Helper()
	out := map[string]string{}
	var walk func(dir string)
	walk = func(dir string) {
		names, err := m.List(dir)
		if err != nil {
			t.Fatalf("List(%s): %v", dir, err)
		}
		for _, name := range names {
			p := path.Join(dir, name)
			info, err := m.Stat(p)
			if err != nil {
				t.Fatalf("Stat(%s): %v", p, err)
			}
			if info.IsDir() {
				out[p] = dirMark
				walk(p)
			} else {
				out[p] = readFile(t, m, p)
			}
		}
	}
	walk("/")
	return out
}

// must 在 err 非 nil 时终止测试，用于让操作序列写成一行一个。
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// create 创建 name、写入 data，按需 Sync，然后关闭。
func create(t *testing.T, m *MemFS, name, data string, sync bool) {
	t.Helper()
	f, err := m.Create(name)
	must(t, err)
	_, err = f.Write([]byte(data))
	must(t, err)
	if sync {
		must(t, f.Sync())
	}
	must(t, f.Close())
}

// TestMemSystemCrash 逐条验证 DU §1.2 的持久化模型：一组操作之后系统崩溃，磁盘上剩下什么。
// 每个用例开始时，/db 已经创建，且根目录已同步（/db 这个目录项本身是持久的）。
func TestMemSystemCrash(t *testing.T) {
	cases := []struct {
		name string
		ops  func(t *testing.T, m *MemFS)
		want map[string]string
	}{
		{
			name: "文件已 fsync、目录没同步 ⇒ 文件消失",
			ops: func(t *testing.T, m *MemFS) {
				create(t, m, "/db/a", "hello", true)
			},
			want: map[string]string{"/db": dirMark},
		},
		{
			name: "目录已同步、文件没 fsync ⇒ 文件在、长度为 0",
			ops: func(t *testing.T, m *MemFS) {
				create(t, m, "/db/a", "hello", false)
				must(t, SyncDir(m, "/db"))
			},
			want: map[string]string{"/db": dirMark, "/db/a": ""},
		},
		{
			name: "文件与目录都已同步 ⇒ 内容完整",
			ops: func(t *testing.T, m *MemFS) {
				create(t, m, "/db/a", "hello", true)
				must(t, SyncDir(m, "/db"))
			},
			want: map[string]string{"/db": dirMark, "/db/a": "hello"},
		},
		{
			name: "fsync 之后追加 ⇒ 只剩 fsync 时的内容",
			ops: func(t *testing.T, m *MemFS) {
				f, err := m.Create("/db/a")
				must(t, err)
				_, err = f.Write([]byte("hello"))
				must(t, err)
				must(t, f.Sync())
				must(t, SyncDir(m, "/db"))
				_, err = f.Write([]byte(" world"))
				must(t, err)
			},
			want: map[string]string{"/db": dirMark, "/db/a": "hello"},
		},
		{
			name: "fsync 之后截断 ⇒ 恢复原长度",
			ops: func(t *testing.T, m *MemFS) {
				create(t, m, "/db/a", "hello", true)
				must(t, SyncDir(m, "/db"))
				f, err := m.OpenReadWrite("/db/a")
				must(t, err)
				must(t, f.Truncate(2))
			},
			want: map[string]string{"/db": dirMark, "/db/a": "hello"},
		},
		{
			name: "删除之后目录没同步 ⇒ 文件回来",
			ops: func(t *testing.T, m *MemFS) {
				create(t, m, "/db/a", "hello", true)
				must(t, SyncDir(m, "/db"))
				must(t, m.Remove("/db/a"))
			},
			want: map[string]string{"/db": dirMark, "/db/a": "hello"},
		},
		{
			name: "改名之后目录没同步 ⇒ 仍是旧名",
			ops: func(t *testing.T, m *MemFS) {
				create(t, m, "/db/a", "hello", true)
				must(t, SyncDir(m, "/db"))
				must(t, m.Rename("/db/a", "/db/b"))
			},
			want: map[string]string{"/db": dirMark, "/db/a": "hello"},
		},
		{
			// DU D0：新建目录之后要逐级同步父目录。这里同步了 /db/x/y 和 /db，漏了 /db/x，
			// 所以 y 这个目录项不持久，y 里已同步的文件也跟着消失。
			name: "新建目录的父目录没同步 ⇒ 整棵子树消失",
			ops: func(t *testing.T, m *MemFS) {
				must(t, m.MkdirAll("/db/x/y", 0o755))
				create(t, m, "/db/x/y/f", "data", true)
				must(t, SyncDir(m, "/db/x/y"))
				must(t, SyncDir(m, "/db"))
			},
			want: map[string]string{"/db": dirMark, "/db/x": dirMark},
		},
		{
			name: "SyncTo 不提供任何保证 ⇒ 数据不持久",
			ops: func(t *testing.T, m *MemFS) {
				f, err := m.Create("/db/a")
				must(t, err)
				must(t, SyncDir(m, "/db"))
				_, err = f.Write([]byte("hello"))
				must(t, err)
				must(t, f.SyncTo(5))
			},
			want: map[string]string{"/db": dirMark, "/db/a": ""},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewMem()
			must(t, m.MkdirAll("/db", 0o755))
			must(t, SyncDir(m, "/"))
			tc.ops(t, m)
			got := snapshot(t, m.CrashClone(SystemCrash))
			if !maps.Equal(got, tc.want) {
				t.Fatalf("崩溃后 = %v\n期望     = %v", got, tc.want)
			}
		})
	}
}

// TestMemProcessCrash 验证进程崩溃保留全部可见内容，并且保留「哪些还没同步」：
// 对进程崩溃的结果再做系统崩溃，应当等于直接做系统崩溃（M1 的嵌套崩溃依赖这一点）。
func TestMemProcessCrash(t *testing.T) {
	m := NewMem()
	must(t, m.MkdirAll("/db", 0o755))
	must(t, SyncDir(m, "/"))
	create(t, m, "/db/a", "synced", true)
	must(t, SyncDir(m, "/db"))
	create(t, m, "/db/b", "unsynced", false)
	must(t, m.Rename("/db/a", "/db/c")) // 同一节点此刻有两个名字：持久的 a、可见的 c

	proc := m.CrashClone(ProcessCrash)
	if got, want := snapshot(t, proc), snapshot(t, m); !maps.Equal(got, want) {
		t.Fatalf("进程崩溃后 = %v，期望与崩溃前相同 %v", got, want)
	}
	direct := snapshot(t, m.CrashClone(SystemCrash))
	nested := snapshot(t, proc.CrashClone(SystemCrash))
	if !maps.Equal(direct, nested) {
		t.Fatalf("ProcessCrash 再 SystemCrash = %v，直接 SystemCrash = %v", nested, direct)
	}
	if want := map[string]string{"/db": dirMark, "/db/a": "synced"}; !maps.Equal(direct, want) {
		t.Fatalf("SystemCrash = %v，期望 %v", direct, want)
	}
}

// TestMemProcessCrashKeepsNodeIdentity 验证克隆保留「一个节点、两个名字」：
// 同目录改名之后、目录同步之前，持久的旧名与可见的新名指向同一个节点。
// 进程崩溃后经新名写入并 Sync，系统崩溃后经旧名读到的必须是新内容；
// 如果克隆把它复制成两个节点，旧名会停留在旧内容上。
func TestMemProcessCrashKeepsNodeIdentity(t *testing.T) {
	m := NewMem()
	must(t, m.MkdirAll("/db", 0o755))
	must(t, SyncDir(m, "/"))
	create(t, m, "/db/a", "old", true)
	must(t, SyncDir(m, "/db"))
	must(t, m.Rename("/db/a", "/db/c"))

	proc := m.CrashClone(ProcessCrash)
	create(t, proc, "/db/c", "new", true) // Create 截断的是同一个节点
	got := snapshot(t, proc.CrashClone(SystemCrash))
	if want := map[string]string{"/db": dirMark, "/db/a": "new"}; !maps.Equal(got, want) {
		t.Fatalf("SystemCrash = %v，期望 %v", got, want)
	}
}

// TestMemCrashReleasesLocks 验证崩溃克隆中没有锁：进程已经死了，flock 随之释放。
func TestMemCrashReleasesLocks(t *testing.T) {
	m := NewMem()
	l, err := m.Lock("/LOCK")
	must(t, err)
	defer l.Close()
	c := m.CrashClone(ProcessCrash)
	l2, err := c.Lock("/LOCK")
	if err != nil {
		t.Fatalf("克隆中加锁失败：%v", err)
	}
	must(t, l2.Close())
	if _, err := m.Lock("/LOCK"); err == nil {
		t.Fatal("原实例中的锁不应受克隆影响")
	}
}

// TestMemTrace 验证轨迹与操作一一对应，且读操作不进入轨迹。
func TestMemTrace(t *testing.T) {
	m := NewMem()
	must(t, m.MkdirAll("db/", 0o755)) // 相对路径与末尾的 "/" 都被规范化为 /db
	f, err := m.Create("/db/a")
	must(t, err)
	_, err = f.Write([]byte("hello"))
	must(t, err)
	_, err = f.WriteAt([]byte("xyz"), 10)
	must(t, err)
	must(t, f.Truncate(4))
	must(t, f.SyncTo(4))
	must(t, f.SyncData())
	must(t, f.Sync())
	must(t, f.Close())
	must(t, SyncDir(m, "/db"))
	_, err = m.Open("/db/a") // 只读打开与读取不进入轨迹
	must(t, err)
	_ = readFile(t, m, "/db/a")
	must(t, m.Rename("/db/a", "/db/b"))
	must(t, m.Remove("/db/b"))
	l, err := m.Lock("/db/LOCK")
	must(t, err)
	must(t, l.Close())

	want := []Op{
		{Kind: OpMkdir, Path: "/db"},
		{Kind: OpCreate, Path: "/db/a"},
		{Kind: OpWrite, Path: "/db/a", Offset: 0, Length: 5},
		{Kind: OpWrite, Path: "/db/a", Offset: 10, Length: 3},
		{Kind: OpTruncate, Path: "/db/a", Length: 4},
		{Kind: OpSyncTo, Path: "/db/a", Length: 4},
		{Kind: OpSyncData, Path: "/db/a"},
		{Kind: OpSync, Path: "/db/a"},
		{Kind: OpSyncDir, Path: "/db"},
		{Kind: OpRename, Path: "/db/a", NewPath: "/db/b"},
		{Kind: OpRemove, Path: "/db/b"},
		{Kind: OpCreate, Path: "/db/LOCK"},
		{Kind: OpLock, Path: "/db/LOCK"},
		{Kind: OpUnlock, Path: "/db/LOCK"},
	}
	if got := m.Trace(); !slices.Equal(got, want) {
		var b strings.Builder
		for i, op := range got {
			fmt.Fprintf(&b, "\n  %s", op)
			if i < len(want) && op != want[i] {
				fmt.Fprintf(&b, "    ← 期望 %s", want[i])
			}
		}
		t.Fatalf("轨迹（共 %d 条，期望 %d 条）：%s", len(got), len(want), b.String())
	}
}

// TestMemRenameAcrossDirsRejected 验证跨目录改名被拒绝（SC-60）。
func TestMemRenameAcrossDirsRejected(t *testing.T) {
	m := NewMem()
	must(t, m.MkdirAll("/a", 0o755))
	must(t, m.MkdirAll("/b", 0o755))
	create(t, m, "/a/f", "x", false)
	if err := m.Rename("/a/f", "/b/f"); err == nil {
		t.Fatal("跨目录改名应当失败")
	}
}

// TestMemRemovedFileStillOpen 验证 Unix 语义：删除后，已打开的句柄仍可读写。
func TestMemRemovedFileStillOpen(t *testing.T) {
	m := NewMem()
	create(t, m, "/a", "hello", false)
	f, err := m.OpenReadWrite("/a")
	must(t, err)
	must(t, m.Remove("/a"))
	_, err = f.WriteAt([]byte("J"), 0)
	must(t, err)
	buf := make([]byte, 5)
	if n, err := f.ReadAt(buf, 0); n != 5 || (err != nil && err != io.EOF) || string(buf) != "Jello" {
		t.Fatalf("ReadAt = %d, %v, %q", n, err, buf)
	}
	must(t, f.Close())
}
