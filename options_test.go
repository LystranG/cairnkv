package cairnkv

import (
	"errors"
	"testing"

	"github.com/LystranG/cairnkv/vfs"
)

// TestOptionsDefaults 验证零值 Options 被填成默认值，且默认值本身合法。
func TestOptionsDefaults(t *testing.T) {
	o := Options{}.withDefaults()
	if o.Comparer != DefaultComparer {
		t.Errorf("Comparer = %v，期望 DefaultComparer", o.Comparer)
	}
	if o.VFS == nil {
		t.Error("VFS 没有填默认值")
	}
	if o.SyncMode != SyncGroupCommit {
		t.Errorf("SyncMode = %d，期望 SyncGroupCommit", o.SyncMode)
	}
	if o.MemTableSize != 4<<20 {
		t.Errorf("MemTableSize = %d，期望 4 MiB", o.MemTableSize)
	}
	if o.Tuning.MemTableCountLimit != 2 {
		t.Errorf("Tuning.MemTableCountLimit = %d，期望 2", o.Tuning.MemTableCountLimit)
	}
	if err := o.validate(); err != nil {
		t.Errorf("默认值不合法：%v", err)
	}

	// 显式设置的值不被覆盖。
	mem := vfs.NewMem()
	o = Options{VFS: mem, SyncMode: NoSync, MemTableSize: 1 << 20}.withDefaults()
	if o.VFS != mem || o.SyncMode != NoSync || o.MemTableSize != 1<<20 {
		t.Errorf("显式设置的值被改动：%+v", o)
	}
}

// TestOptionsValidate 用边界值检查取值范围（DU §2.5、SC-53）。
func TestOptionsValidate(t *testing.T) {
	cases := []struct {
		name  string
		opts  Options
		valid bool
	}{
		{"MemTableSize 下限", Options{MemTableSize: 64 << 10}, true},
		{"MemTableSize 低于下限", Options{MemTableSize: 64<<10 - 1}, false},
		{"MemTableSize 上限", Options{MemTableSize: 1 << 30}, true},
		{"MemTableSize 高于上限", Options{MemTableSize: 1<<30 + 1}, false},
		{"MemTableSize 为负", Options{MemTableSize: -1}, false},
		{"MemTableCountLimit 为 1", Options{Tuning: TuningOptions{MemTableCountLimit: 1}}, false},
		{"MemTableCountLimit 为 2", Options{Tuning: TuningOptions{MemTableCountLimit: 2}}, true},
		{"SyncMode 为最后一个合法值", Options{SyncMode: NoSync}, true},
		{"SyncMode 越界", Options{SyncMode: NoSync + 1}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.opts.withDefaults().validate()
			if tc.valid && err != nil {
				t.Fatalf("应当合法，实际 %v", err)
			}
			if !tc.valid && !errors.Is(err, ErrInvalidOptions) {
				t.Fatalf("应当返回 ErrInvalidOptions，实际 %v", err)
			}
		})
	}
}
