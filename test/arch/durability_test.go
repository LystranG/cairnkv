package arch

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// m1DurabilityIDs 列出 M1 阶段必须落实的 docs/durability.md 编号（I-5(b)）：
// 每个编号在代码中必须恰好有 1 处 `// durability: define <编号>`，且至少被 1 个测试函数名引用。
var m1DurabilityIDs = []string{
	"AP-1", "AP-2", "AP-3",
	"INV-1", "INV-2", "INV-3", "INV-4", "INV-5", "INV-6", "INV-7", "INV-8", "INV-9",
	"L1", "L2", "L3", "L4", "L5", "L6", "L7", "L8", "L9", "L10", "L11",
	"W1", "W2", "W3", "W4",
	"D0", "D5", "D6",
	"PS-1", "PS-2", "PS-5",
	"E1", "E2", "E3", "E4", "E5", "E6",
	"C1", "C2", "C3", "C4", "C5", "C6",
	"PC-1", "PC-2", "PC-3", "PC-4",
	"T1", "T2", "T3", "T4", "T5", "T6",
}

// deferredDurabilityIDs 列出属于 M2 / M3 的 docs/durability.md 编号；
// 随 M2 / M3 落地逐项移入上方激活清单，确保文档中所有编号都在台账视野之内。
var deferredDurabilityIDs = []string{
	"INV-10",
	"MI-1", "MI-2", "MI-3", "MI-4",
	"CP-1", "CP-2",
	"ST-1", "ST-2", "ST-3", "ST-4",
	"F1", "F2", "F3", "F4", "F5", "F6", "F7", "F8",
	"K1", "K2", "K3", "K4", "K5", "K6",
	"P1", "P2", "P3", "P4",
	"S1", "S2", "S3", "S4", "S5", "S6",
	"D1", "D2", "D3", "D4",
	"N1", "N2", "N3", "N4", "N5", "N6", "N7", "N8",
	"R1", "R2", "R3", "R4", "R5", "R6", "R7", "R8", "R9", "R10", "R11", "R12",
	"PS-3", "PS-4",
}

var (
	reDurabilityDirective = regexp.MustCompile(`//\s*durability:\s*(define|see)\s+([A-Z]+-?[0-9]+)`)
	reTestFunc            = regexp.MustCompile(`(?m)^func\s+(Test[A-Za-z0-9_]+)\s*\(`)
)

// TestDurabilityLedger 验证 spec-closure I-5(b) 持久化台账守卫：
//  1. 激活集与延后集互不相交，且每个编号均真实存在于 docs/durability.md；
//  2. 源码中每个 `// durability: define/see` 均指向合法编号；
//  3. 每个 M1 激活编号恰有 1 处 `define` 主落点，且至少被 1 个 `func Test...` 名称引用。
func TestDurabilityLedger(t *testing.T) {
	root := filepath.Join("..", "..")
	docBytes, err := os.ReadFile(filepath.Join(root, "docs", "durability.md"))
	if err != nil {
		t.Fatalf("read docs/durability.md: %v", err)
	}
	docText := string(docBytes)

	known := make(map[string]bool, len(m1DurabilityIDs)+len(deferredDurabilityIDs))
	active := make(map[string]bool, len(m1DurabilityIDs))
	for _, id := range m1DurabilityIDs {
		if active[id] {
			t.Fatalf("duplicate active durability ID %s", id)
		}
		if !strings.Contains(docText, id) {
			t.Fatalf("active ID %s not found in docs/durability.md", id)
		}
		active[id] = true
		known[id] = true
	}
	for _, id := range deferredDurabilityIDs {
		if known[id] {
			t.Fatalf("ID %s appears in both active and deferred lists", id)
		}
		if !strings.Contains(docText, id) {
			t.Fatalf("deferred ID %s not found in docs/durability.md", id)
		}
		known[id] = true
	}

	defines, sees, testNames := scanDurabilityAnnotations(t, root)
	for _, v := range checkDurabilityLedger(active, known, defines, sees, testNames) {
		t.Error(v)
	}
}

// TestDurabilityLedgerReportsViolations 用合成数据确保台账检查器能抓出缺失 define、重复 define、未知编号与缺测试引用。
func TestDurabilityLedgerReportsViolations(t *testing.T) {
	active := map[string]bool{"INV-1": true, "INV-2": true, "L1": true}
	known := map[string]bool{"INV-1": true, "INV-2": true, "L1": true}
	defines := map[string][]string{
		"INV-1": {"a.go:1", "b.go:2"}, // 重复 define
		"L1":    {"c.go:3"},           // 合法 define，但缺测试名引用
		"FAKE1": {"d.go:4"},           // 未知编号
	}
	sees := map[string][]string{
		"NOPE-9": {"e.go:5"}, // 未知编号
	}
	testNames := []string{"TestINV1_Something", "TestINV2_Something"}

	violations := checkDurabilityLedger(active, known, defines, sees, testNames)
	got := strings.Join(violations, "\n")
	wants := []string{
		"INV-1 有 2 处 durability: define",
		"INV-2 缺少 durability: define",
		"L1 未被任何测试名引用",
		"未知编号 FAKE1",
		"未知编号 NOPE-9",
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("缺少违规报告 %q；实际报告：\n%s", w, got)
		}
	}
}

func scanDurabilityAnnotations(t *testing.T, root string) (defines, sees map[string][]string, testNames []string) {
	t.Helper()
	defines = map[string][]string{}
	sees = map[string][]string{}

	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if p != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "graphify-out") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		// 跳过本测试文件自身的示例注释。
		if filepath.ToSlash(rel) == "test/arch/durability_test.go" {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		lines := strings.Split(string(raw), "\n")
		for idx, line := range lines {
			for _, m := range reDurabilityDirective.FindAllStringSubmatch(line, -1) {
				loc := fmt.Sprintf("%s:%d", filepath.ToSlash(rel), idx+1)
				if m[1] == "define" {
					defines[m[2]] = append(defines[m[2]], loc)
				} else {
					sees[m[2]] = append(sees[m[2]], loc)
				}
			}
		}
		if strings.HasSuffix(p, "_test.go") {
			for _, m := range reTestFunc.FindAllStringSubmatch(string(raw), -1) {
				testNames = append(testNames, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return defines, sees, testNames
}

func checkDurabilityLedger(active, known map[string]bool, defines, sees map[string][]string, testNames []string) []string {
	var violations []string
	for id, locs := range defines {
		if !known[id] {
			violations = append(violations, fmt.Sprintf("durability: define 使用了未知编号 %s（%s）", id, strings.Join(locs, ", ")))
		}
	}
	for id, locs := range sees {
		if !known[id] {
			violations = append(violations, fmt.Sprintf("durability: see 使用了未知编号 %s（%s）", id, strings.Join(locs, ", ")))
		}
	}

	sortedActive := make([]string, 0, len(active))
	for id := range active {
		sortedActive = append(sortedActive, id)
	}
	slices.Sort(sortedActive)

	for _, id := range sortedActive {
		locs := defines[id]
		switch len(locs) {
		case 0:
			violations = append(violations, fmt.Sprintf("%s 缺少 durability: define 主落点", id))
		case 1:
		default:
			violations = append(violations, fmt.Sprintf("%s 有 %d 处 durability: define（须恰有 1 处）：%s", id, len(locs), strings.Join(locs, ", ")))
		}
		if !testNamesReferenceID(testNames, id) {
			violations = append(violations, fmt.Sprintf("%s 未被任何测试名引用（须至少被 1 个 func Test... 覆盖）", id))
		}
	}
	return violations
}

// testNamesReferenceID 检查编号是否被测试函数名显式引用，支持连字符省略（如 AP-1 ↔ AP1）与区间表达（如 L1ToL11、E1ToE6、C1ToC6、T1ToT5）。
func testNamesReferenceID(testNames []string, id string) bool {
	compact := strings.ReplaceAll(id, "-", "")
	prefix, num, hasNum := splitIDPrefixNum(compact)
	for _, name := range testNames {
		if strings.Contains(name, compact) {
			return true
		}
		if hasNum && testNameCoversRange(name, prefix, num) {
			return true
		}
	}
	return false
}

func splitIDPrefixNum(compact string) (prefix string, num int, ok bool) {
	i := 0
	for i < len(compact) && compact[i] >= 'A' && compact[i] <= 'Z' {
		i++
	}
	if i == 0 || i == len(compact) {
		return "", 0, false
	}
	n := 0
	for j := i; j < len(compact); j++ {
		if compact[j] < '0' || compact[j] > '9' {
			return "", 0, false
		}
		n = n*10 + int(compact[j]-'0')
	}
	return compact[:i], n, true
}

func testNameCoversRange(name, prefix string, target int) bool {
	// 匹配形如 "<prefix><start>To<prefix><end>" 的区间测试名，例如 L1ToL11、C1ToC6、E1ToE6、T1ToT5。
	re := regexp.MustCompile(prefix + `([0-9]+)To` + prefix + `([0-9]+)`)
	for _, m := range re.FindAllStringSubmatch(name, -1) {
		var lo, hi int
		_, _ = fmt.Sscanf(m[1], "%d", &lo)
		_, _ = fmt.Sscanf(m[2], "%d", &hi)
		if target >= lo && target <= hi {
			return true
		}
	}
	return false
}
