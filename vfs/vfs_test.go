package vfs

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"
)

// fsFactory 创建一个空的文件系统实例，并给出其中一个已存在、可随意使用的目录。
type fsFactory struct {
	name string
	new  func(t *testing.T) (FS, string)
}

// factories 列出参与一致性测试的全部实现：同一套用例必须在每个实现上得到相同结果。
func factories() []fsFactory {
	return []fsFactory{
		{"os", func(t *testing.T) (FS, string) { return Default(), t.TempDir() }},
		{"mem", func(t *testing.T) (FS, string) {
			m := NewMem()
			if err := m.MkdirAll("/tmp/test", 0o755); err != nil {
				t.Fatal(err)
			}
			return m, "/tmp/test"
		}},
	}
}

// forEachFS 在每个实现上运行 fn，子测试名为实现名。
func forEachFS(t *testing.T, fn func(t *testing.T, fsys FS, dir string)) {
	for _, f := range factories() {
		t.Run(f.name, func(t *testing.T) {
			fsys, dir := f.new(t)
			fn(t, fsys, dir)
		})
	}
}

// writeFile 创建 name 并写入 data，失败即终止测试。
func writeFile(t *testing.T, fsys FS, name, data string) {
	t.Helper()
	f, err := fsys.Create(name)
	if err != nil {
		t.Fatalf("Create(%s): %v", name, err)
	}
	if _, err := f.Write([]byte(data)); err != nil {
		t.Fatalf("Write(%s): %v", name, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close(%s): %v", name, err)
	}
}

// readFile 以只读方式打开 name 并读出全部内容。
func readFile(t *testing.T, fsys FS, name string) string {
	t.Helper()
	f, err := fsys.Open(name)
	if err != nil {
		t.Fatalf("Open(%s): %v", name, err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("ReadAll(%s): %v", name, err)
	}
	return string(data)
}

func TestCreateWriteRead(t *testing.T) {
	forEachFS(t, func(t *testing.T, fsys FS, dir string) {
		name := filepath.Join(dir, "a")
		f, err := fsys.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt([]byte(" world"), 5); err != nil {
			t.Fatal(err)
		}
		if info, err := f.Stat(); err != nil || info.Size() != 11 {
			t.Fatalf("Stat = %v, %v；期望大小 11", info, err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		if got := readFile(t, fsys, name); got != "hello world" {
			t.Fatalf("内容 = %q", got)
		}
		r, err := fsys.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		buf := make([]byte, 5)
		if n, err := r.ReadAt(buf, 6); n != 5 || err != nil || string(buf) != "world" {
			t.Fatalf("ReadAt(6) = %d, %v, %q", n, err, buf)
		}
		// io.ReaderAt 的约定：读不满时必须返回非 nil 错误，到达文件尾为 io.EOF。
		if n, err := r.ReadAt(buf, 8); n != 3 || err != io.EOF {
			t.Fatalf("越过文件尾的 ReadAt = %d, %v；期望 3, io.EOF", n, err)
		}
		if info, err := fsys.Stat(name); err != nil || info.Size() != 11 || info.IsDir() {
			t.Fatalf("FS.Stat = %v, %v", info, err)
		}
	})
}

func TestCreateTruncatesExisting(t *testing.T) {
	forEachFS(t, func(t *testing.T, fsys FS, dir string) {
		name := filepath.Join(dir, "a")
		writeFile(t, fsys, name, "old content")
		writeFile(t, fsys, name, "new")
		if got := readFile(t, fsys, name); got != "new" {
			t.Fatalf("内容 = %q，期望 Create 截断已有文件", got)
		}
	})
}

func TestOpenIsReadOnly(t *testing.T) {
	forEachFS(t, func(t *testing.T, fsys FS, dir string) {
		name := filepath.Join(dir, "a")
		writeFile(t, fsys, name, "x")
		f, err := fsys.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.Write([]byte("y")); err == nil {
			t.Fatal("只读句柄的 Write 应当失败")
		}
		if err := f.Truncate(0); err == nil {
			t.Fatal("只读句柄的 Truncate 应当失败")
		}
	})
}

func TestOpenReadWriteAndTruncate(t *testing.T) {
	forEachFS(t, func(t *testing.T, fsys FS, dir string) {
		name := filepath.Join(dir, "a")
		writeFile(t, fsys, name, "abcdef")
		f, err := fsys.OpenReadWrite(name)
		if err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, fsys, name); got != "abcdef" {
			t.Fatalf("OpenReadWrite 不应截断：内容 = %q", got)
		}
		if err := f.Truncate(3); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, fsys, name); got != "abc" {
			t.Fatalf("缩短后内容 = %q", got)
		}
		if err := f.Truncate(5); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, fsys, name); got != "abc\x00\x00" {
			t.Fatalf("加长后内容 = %q，期望补零", got)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMissingFile(t *testing.T) {
	forEachFS(t, func(t *testing.T, fsys FS, dir string) {
		name := filepath.Join(dir, "missing")
		_, errOpen := fsys.Open(name)
		_, errRW := fsys.OpenReadWrite(name)
		_, errStat := fsys.Stat(name)
		errRemove := fsys.Remove(name)
		for i, err := range []error{errOpen, errRW, errStat, errRemove} {
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("第 %d 个操作的错误 = %v，期望 fs.ErrNotExist", i, err)
			}
		}
	})
}

func TestRenameAndRemove(t *testing.T) {
	forEachFS(t, func(t *testing.T, fsys FS, dir string) {
		a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
		writeFile(t, fsys, a, "A")
		writeFile(t, fsys, b, "B")
		if err := fsys.Rename(a, b); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, fsys, b); got != "A" {
			t.Fatalf("Rename 应替换已有目标：内容 = %q", got)
		}
		if _, err := fsys.Stat(a); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("改名后旧名仍存在：%v", err)
		}
		d := filepath.Join(dir, "d")
		if err := fsys.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := fsys.Rename(d, b); err == nil {
			t.Fatal("把目录改名到已有文件上应当失败")
		}
		if err := fsys.Remove(d); err != nil {
			t.Fatal(err)
		}
		if err := fsys.Remove(b); err != nil {
			t.Fatal(err)
		}
		if names, err := fsys.List(dir); err != nil || len(names) != 0 {
			t.Fatalf("删除后 List = %v, %v", names, err)
		}
	})
}

func TestListAndMkdirAll(t *testing.T) {
	forEachFS(t, func(t *testing.T, fsys FS, dir string) {
		for _, n := range []string{"c", "a", "b"} {
			writeFile(t, fsys, filepath.Join(dir, n), n)
		}
		sub := filepath.Join(dir, "d", "e")
		for range 2 { // 第二次调用验证幂等
			if err := fsys.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if info, err := fsys.Stat(sub); err != nil || !info.IsDir() {
			t.Fatalf("Stat(%s) = %v, %v", sub, info, err)
		}
		names, err := fsys.List(dir)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"a", "b", "c", "d"}; !slices.Equal(names, want) {
			t.Fatalf("List = %v，期望 %v", names, want)
		}
		if err := fsys.Remove(filepath.Join(dir, "d")); err == nil {
			t.Fatal("删除非空目录应当失败")
		}
	})
}

func TestLockIsExclusive(t *testing.T) {
	forEachFS(t, func(t *testing.T, fsys FS, dir string) {
		name := filepath.Join(dir, "LOCK")
		l1, err := fsys.Lock(name)
		if err != nil {
			t.Fatal(err)
		}
		// 同一进程第二次加锁也必须失败（DU R1：同进程重复打开同一个库会在这里失败）。
		if l2, err := fsys.Lock(name); err == nil {
			l2.Close()
			t.Fatal("第二次 Lock 应当失败")
		}
		if err := l1.Close(); err != nil {
			t.Fatal(err)
		}
		l3, err := fsys.Lock(name)
		if err != nil {
			t.Fatalf("释放后重新 Lock 失败：%v", err)
		}
		l3.Close()
	})
}

func TestSyncPrimitives(t *testing.T) {
	forEachFS(t, func(t *testing.T, fsys FS, dir string) {
		name := filepath.Join(dir, "a")
		f, err := fsys.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		data := bytes.Repeat([]byte("x"), 8192)
		if _, err := f.Write(data); err != nil {
			t.Fatal(err)
		}
		for i, err := range []error{f.SyncTo(4096), f.SyncTo(0), f.SyncData(), f.Sync(), f.Close()} {
			if err != nil {
				t.Errorf("第 %d 个同步调用失败：%v", i, err)
			}
		}
		if err := SyncDir(fsys, dir); err != nil {
			t.Fatalf("SyncDir: %v", err)
		}
		if _, err := fsys.OpenDir(name); err == nil {
			t.Fatal("对普通文件 OpenDir 应当失败")
		}
		// 目录句柄只允许 Sync、Stat、Close（File 的注释）。
		d, err := fsys.OpenDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Sync(); err != nil {
			t.Fatalf("目录 Sync: %v", err)
		}
		if info, err := d.Stat(); err != nil || !info.IsDir() {
			t.Fatalf("目录 Stat = %v, %v", info, err)
		}
		_, errWrite := d.Write([]byte("x"))
		_, errReadAt := d.ReadAt(make([]byte, 1), 0)
		for i, err := range []error{d.SyncData(), d.SyncTo(1), errWrite, errReadAt, d.Truncate(0)} {
			if err == nil {
				t.Errorf("目录句柄的第 %d 个非 Sync 操作应当失败", i)
			}
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if err := SyncDir(fsys, filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("对不存在的目录 SyncDir = %v，期望 fs.ErrNotExist", err)
		}
	})
}
