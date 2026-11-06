package base

import (
	"bytes"
	"testing"
)

// TestBytewiseExamples 用手写的期望值检查 Separator 与 Successor 的典型情形。
func TestBytewiseExamples(t *testing.T) {
	c := DefaultComparer
	if c.Name() != "cairnkv.BytewiseComparator" {
		t.Errorf("Name() = %q", c.Name())
	}
	separators := []struct{ a, b, want string }{
		{"abc1xyz", "abc3", "abc2"},          // LevelDB 的经典例子：第一处不同的字节加一并截断
		{"abc", "abd", "abc"},                // a[i] + 1 == b[i]：无法缩短
		{"abc", "abcd", "abc"},               // a 是 b 的前缀
		{"", "a", ""},                        // 空键是任何键的前缀
		{"\xff\x01", "\xff\x05", "\xff\x02"}, // 共同前缀里有 0xff 不影响
		{"a\xff\xff", "c", "b"},              // 截断丢掉了 a 的尾部
	}
	for _, s := range separators {
		if got := c.Separator([]byte(s.a), []byte(s.b)); string(got) != s.want {
			t.Errorf("Separator(%q, %q) = %q，期望 %q", s.a, s.b, got, s.want)
		}
	}
	successors := []struct{ a, want string }{
		{"abc", "b"},
		{"\xff\xffa", "\xff\xffb"},
		{"\xff\xff", "\xff\xff"}, // 全是 0xff：没有更短的后继
		{"", ""},
	}
	for _, s := range successors {
		if got := c.Successor([]byte(s.a)); string(got) != s.want {
			t.Errorf("Successor(%q) = %q，期望 %q", s.a, got, s.want)
		}
	}
}

// FuzzSeparator 检查契约 a ≤ Separator(a, b) < b，以及输入不被修改。
// 种子随 go test 运行；`go test -fuzz=FuzzSeparator ./internal/base` 可以长跑。
func FuzzSeparator(f *testing.F) {
	f.Add([]byte("abc1xyz"), []byte("abc3"))
	f.Add([]byte("abc"), []byte("abcd"))
	f.Add([]byte("\xfe"), []byte("\xff\x00"))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		c := DefaultComparer
		switch c.Compare(a, b) {
		case 0:
			return // 契约要求 a < b
		case 1:
			a, b = b, a
		}
		a0, b0 := bytes.Clone(a), bytes.Clone(b)
		x := c.Separator(a, b)
		if c.Compare(a, x) > 0 || c.Compare(x, b) >= 0 {
			t.Fatalf("Separator(%q, %q) = %q，不满足 a ≤ x < b", a, b, x)
		}
		if !bytes.Equal(a, a0) || !bytes.Equal(b, b0) {
			t.Fatalf("Separator 修改了输入")
		}
	})
}

// FuzzSuccessor 检查契约 Successor(a) ≥ a，以及输入不被修改。
func FuzzSuccessor(f *testing.F) {
	f.Add([]byte("abc"))
	f.Add([]byte("\xff\xff"))
	f.Fuzz(func(t *testing.T, a []byte) {
		c := DefaultComparer
		a0 := bytes.Clone(a)
		if x := c.Successor(a); c.Compare(x, a) < 0 {
			t.Fatalf("Successor(%q) = %q，不满足 x ≥ a", a, x)
		}
		if !bytes.Equal(a, a0) {
			t.Fatalf("Successor 修改了输入")
		}
	})
}
