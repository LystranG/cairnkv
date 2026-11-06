package arch

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// modulePath 是本模块的模块路径（SC-13）。
const modulePath = "github.com/LystranG/cairnkv"

// internalLayers 给 internal 下的每个顶层子包分配层号：只允许引用层号更小的包。
// 同层之间互不引用；同一个子包内部的子目录（如 internal/wal/x）不受限制。
// 表中列出了草案 §6.1 规划的全部包；新增包必须先在这里归层（SC-62）。
var internalLayers = map[string]int{
	"base":       0, // 错误与 Comparer，零依赖（SC-59）
	"keys":       1, // 内部键
	"errorfs":    1, // 故障注入包装，只依赖公开的 vfs
	"wal":        2,
	"memtable":   2,
	"filter":     2,
	"cache":      2,
	"metrics":    2,
	"sstable":    3, // 会用到 filter、cache
	"manifest":   4, // 版本元数据会引用 sstable 的文件描述
	"compaction": 5,
	"engine":     6, // 装配全部组件
}

// allowedThirdParty 是允许的非标准库依赖（按模块路径前缀匹配）。
var allowedThirdParty = []string{
	"github.com/klauspost/compress", // SC-15
}

// pkgInfo 是 `go list -json` 输出中本检查用到的字段。
type pkgInfo struct {
	ImportPath   string
	Imports      []string // 非测试文件的导入：依赖方向与第三方白名单都检查
	TestImports  []string // 同包 _test.go 的导入：只检查第三方白名单
	XTestImports []string // 外部测试包（package xxx_test）的导入：只检查第三方白名单
}

// TestDependencyRules 对真实模块执行全部检查。
func TestDependencyRules(t *testing.T) {
	pkgs := listPackages(t)
	if len(pkgs) == 0 {
		t.Fatal("go list 没有列出任何包")
	}
	for _, v := range checkPackages(pkgs) {
		t.Error(v)
	}
}

// TestCheckerReportsViolations 用人造的导入表确认检查器确实会报错，
// 防止检查器本身坏掉却一直「通过」。
func TestCheckerReportsViolations(t *testing.T) {
	pkgs := []pkgInfo{
		{ImportPath: modulePath + "/internal/wal", Imports: []string{modulePath + "/internal/engine"}},
		{ImportPath: modulePath + "/vfs", Imports: []string{modulePath + "/internal/base"}},
		{ImportPath: modulePath + "/internal/base", Imports: []string{modulePath + "/server"}},
		{ImportPath: modulePath + "/server", Imports: []string{modulePath + "/internal/keys"}},
		{ImportPath: modulePath + "/internal/unknown"},
		{ImportPath: modulePath, Imports: []string{"github.com/example/dep", "fmt"}},
		{ImportPath: modulePath + "/vfs", XTestImports: []string{"github.com/example/testlib"}},
		// 合法的引用，不应报错：
		{ImportPath: modulePath + "/internal/sstable", Imports: []string{modulePath + "/internal/filter", modulePath + "/vfs", "github.com/klauspost/compress/s2"}},
	}
	got := strings.Join(checkPackages(pkgs), "\n")
	wants := []string{
		"internal/wal 引用了同层或更高层的 internal/engine",
		"vfs 引用了 internal/base",
		"internal/base 引用了 server",
		"server 引用了 internal/keys",
		"internal/unknown 未在 internalLayers 中归层",
		"引用了白名单之外的第三方依赖 github.com/example/dep",
		"vfs 的测试引用了白名单之外的第三方依赖 github.com/example/testlib",
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("缺少违规报告 %q；实际报告：\n%s", w, got)
		}
	}
	if n := len(checkPackages(pkgs)); n != len(wants) {
		t.Errorf("报告了 %d 条违规，期望 %d 条：\n%s", n, len(wants), got)
	}
}

// listPackages 在模块根目录执行 `go list -json ./...`，返回本模块的全部包。
func listPackages(t *testing.T) []pkgInfo {
	t.Helper()
	cmd := exec.Command("go", "list", "-json", "./...")
	cmd.Dir = filepath.Join("..", "..") // 测试的工作目录是 test/arch
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list 失败：%v\n%s", err, stderr.String())
	}
	// go list -json 输出的是一串相邻的 JSON 对象，不是数组，需要逐个解码。
	var pkgs []pkgInfo
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p pkgInfo
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("解析 go list 输出失败：%v", err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}

// checkPackages 返回全部违规描述；没有违规时返回空切片。
func checkPackages(pkgs []pkgInfo) []string {
	var violations []string
	report := func(format string, args ...any) {
		violations = append(violations, fmt.Sprintf(format, args...))
	}
	for _, p := range pkgs {
		from := relPath(p.ImportPath)
		if top, ok := internalTop(from); ok {
			if _, known := internalLayers[top]; !known {
				report("%s 未在 internalLayers 中归层", from)
			}
		}
		for _, imp := range p.Imports {
			if isStdlib(imp) {
				continue
			}
			if !inModule(imp) {
				if !allowedDependency(imp) {
					report("%s 引用了白名单之外的第三方依赖 %s", displayName(from), imp)
				}
				continue
			}
			if msg := checkEdge(from, relPath(imp)); msg != "" {
				report("%s", msg)
			}
		}
		// 测试文件的导入不参与依赖方向检查（同包测试引用更高层会形成导入环，编译器已经拦下；
		// 外部测试包引用任意包都不影响生产代码的分层），但第三方依赖同样只能来自白名单。
		for _, imp := range slices.Concat(p.TestImports, p.XTestImports) {
			if !isStdlib(imp) && !inModule(imp) && !allowedDependency(imp) {
				report("%s 的测试引用了白名单之外的第三方依赖 %s", displayName(from), imp)
			}
		}
	}
	return violations
}

// checkEdge 检查模块内的一条导入边 from → to（都是相对模块根的路径，根包为 ""），
// 违规时返回描述，否则返回 ""。规则见草案 §6.2。
func checkEdge(from, to string) string {
	fromTop, fromInternal := internalTop(from)
	toTop, toInternal := internalTop(to)
	switch {
	case fromInternal && (under(to, "server") || under(to, "client") || under(to, "proto") || under(to, "cmd")):
		return fmt.Sprintf("%s 引用了 %s：internal 不得引用 server、client、proto、cmd", from, to)
	case (under(from, "server") || under(from, "client")) && toInternal:
		return fmt.Sprintf("%s 引用了 %s：server、client 只能使用公开 API", from, to)
	case under(from, "vfs") && toInternal:
		return fmt.Sprintf("%s 引用了 %s：vfs 不得引用 internal", from, to)
	case fromInternal && toInternal && fromTop != toTop:
		fromLayer, ok1 := internalLayers[fromTop]
		toLayer, ok2 := internalLayers[toTop]
		if ok1 && ok2 && toLayer >= fromLayer {
			return fmt.Sprintf("%s 引用了同层或更高层的 %s（层号 %d → %d）", from, to, fromLayer, toLayer)
		}
	}
	return ""
}

// relPath 把导入路径转成相对模块根的路径，根包返回 ""。
func relPath(importPath string) string {
	return strings.TrimPrefix(strings.TrimPrefix(importPath, modulePath), "/")
}

// internalTop 返回 internal 下的顶层子包名，例如 "internal/wal/x" → ("wal", true)。
func internalTop(rel string) (string, bool) {
	rest, ok := strings.CutPrefix(rel, "internal/")
	if !ok {
		return "", false
	}
	top, _, _ := strings.Cut(rest, "/")
	return top, true
}

// under 判断 rel 是否等于 dir 或位于 dir 之下。
func under(rel, dir string) bool {
	return rel == dir || strings.HasPrefix(rel, dir+"/")
}

// inModule 判断导入路径是否属于本模块。
func inModule(importPath string) bool {
	return importPath == modulePath || strings.HasPrefix(importPath, modulePath+"/")
}

// isStdlib 用 Go 工具链的约定判断标准库：第一段路径不含点号。
func isStdlib(importPath string) bool {
	first, _, _ := strings.Cut(importPath, "/")
	return !strings.Contains(first, ".")
}

// allowedDependency 判断第三方依赖是否在白名单中。
func allowedDependency(importPath string) bool {
	for _, prefix := range allowedThirdParty {
		if importPath == prefix || strings.HasPrefix(importPath, prefix+"/") {
			return true
		}
	}
	return false
}

// displayName 给根包一个可读的名字，用于报告。
func displayName(rel string) string {
	if rel == "" {
		return "根包"
	}
	return rel
}
