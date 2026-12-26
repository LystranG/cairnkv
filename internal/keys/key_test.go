package keys

import (
	"bytes"
	"errors"
	"testing"

	"github.com/LystranG/cairnkv/internal/base"
)

func TestInternalKeyRoundTripAndLayout(t *testing.T) {
	// 手算校验：userKey = "k" (0x6b)，seq = 10 (0x0a)，kind = Set (1)
	// trailer = (10 << 8) | 1 = 0x0a01，小端字节为 01 0a 00 00 00 00 00 00。
	got := MakeInternalKey([]byte("k"), 10, KindSet)
	want := []byte{0x6b, 0x01, 0x0a, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
	if !bytes.Equal(got, want) {
		t.Fatalf("MakeInternalKey = %x, want %x", got, want)
	}

	uk, seq, kind, err := ValidateDataKey(got)
	if err != nil {
		t.Fatalf("ValidateDataKey: %v", err)
	}
	if !bytes.Equal(uk, []byte("k")) || seq != 10 || kind != KindSet {
		t.Fatalf("got (%q, %d, %d), want (\"k\", 10, 1)", uk, seq, kind)
	}

	// 空用户键也合法。
	empty := MakeInternalKey(nil, SeqMaxUser, KindDelete)
	uk, seq, kind, err = ValidateDataKey(empty)
	if err != nil {
		t.Fatalf("ValidateDataKey(empty): %v", err)
	}
	if len(uk) != 0 || seq != SeqMaxUser || kind != KindDelete {
		t.Fatalf("got (%q, %d, %d), want (\"\", %d, %d)", uk, seq, kind, SeqMaxUser, KindDelete)
	}

	// 合法查找键：(SeqMax, KindSeek)。
	seek := MakeSeekKey([]byte("sep"), SeqMax)
	uk, seq, kind, err = ValidateSeekKey(seek)
	if err != nil {
		t.Fatalf("ValidateSeekKey: %v", err)
	}
	if !bytes.Equal(uk, []byte("sep")) || seq != SeqMax || kind != KindSeek {
		t.Fatalf("got (%q, %d, %d)", uk, seq, kind)
	}
	if _, _, _, err := ValidateInternalKey(seek); err != nil {
		t.Fatalf("ValidateInternalKey(seek): %v", err)
	}
}

func TestInternalCompareOrderAndLittleEndianTrap(t *testing.T) {
	cmp := base.DefaultComparer

	// 关键边界：seq=256 (0x0100) 与 seq=255 (0x00ff) 的小端字节序在低位字节上是 0x00 < 0xff，
	// 若误用 bytes.Compare 会把 seq=256 排在 seq=255 后面。
	k256 := MakeInternalKey([]byte("a"), 256, KindSet)
	k255 := MakeInternalKey([]byte("a"), 255, KindSet)
	if c := InternalCompare(cmp, k256, k255); c >= 0 {
		t.Fatalf("InternalCompare(seq=256, seq=255) = %d, want < 0", c)
	}
	if c := InternalCompare(cmp, k255, k256); c <= 0 {
		t.Fatalf("InternalCompare(seq=255, seq=256) = %d, want > 0", c)
	}

	// 完整排序序列：用户键升序，同键按 trailer 数值降序。
	ordered := [][]byte{
		MakeSeekKey([]byte("a"), SeqMax),
		MakeSeekKey([]byte("a"), 300),
		MakeInternalKey([]byte("a"), 300, KindDelete), // kind 2 > kind 1
		MakeInternalKey([]byte("a"), 300, KindSet),
		MakeInternalKey([]byte("a"), 256, KindSet),
		MakeInternalKey([]byte("a"), 255, KindSet),
		MakeInternalKey([]byte("a"), 10, KindSet),
		MakeSeekKey([]byte("b"), SeqMax),
		MakeInternalKey([]byte("b"), 10, KindSet),
	}
	for i := range ordered {
		if c := InternalCompare(cmp, ordered[i], ordered[i]); c != 0 {
			t.Fatalf("self compare at %d = %d, want 0", i, c)
		}
		for j := i + 1; j < len(ordered); j++ {
			if c := InternalCompare(cmp, ordered[i], ordered[j]); c >= 0 {
				t.Errorf("ordered[%d] should be < ordered[%d], got %d", i, j, c)
			}
			if c := InternalCompare(cmp, ordered[j], ordered[i]); c <= 0 {
				t.Errorf("ordered[%d] should be > ordered[%d], got %d", j, i, c)
			}
		}
	}
}

func TestValidateRejectsMalformedKeys(t *testing.T) {
	cases := []struct {
		name string
		key  []byte
	}{
		{"empty", nil},
		{"short_7_bytes", []byte{1, 2, 3, 4, 5, 6, 7}},
		{"kind_invalid_0", MakeInternalKey([]byte("a"), 10, KindInvalid)},
		{"kind_reserved_3", MakeInternalKey([]byte("a"), 10, Kind(3))},
		{"kind_reserved_8", MakeInternalKey([]byte("a"), 10, Kind(8))},
		{"kind_unassigned_200", MakeInternalKey([]byte("a"), 10, Kind(200))},
		{"seq_0", MakeInternalKey([]byte("a"), 0, KindSet)},
		{"seq_9_reserved", MakeInternalKey([]byte("a"), 9, KindSet)},
		{"seq_max_with_set", MakeInternalKey([]byte("a"), SeqMax, KindSet)},
		{"seq_max_with_delete", MakeInternalKey([]byte("a"), SeqMax, KindDelete)},
		{"seek_with_non_max_seq", MakeSeekKey([]byte("a"), 100)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, err := ValidateDataKey(tc.key); !errors.Is(err, base.ErrCorruption) {
				t.Errorf("ValidateDataKey(%s) err = %v, want ErrCorruption", tc.name, err)
			}
			if _, _, _, err := ValidateInternalKey(tc.key); !errors.Is(err, base.ErrCorruption) {
				t.Errorf("ValidateInternalKey(%s) err = %v, want ErrCorruption", tc.name, err)
			}
		})
	}

	// 合法查找键不得被 ValidateDataKey 接受；合法数据键不得被 ValidateSeekKey 接受。
	if _, _, _, err := ValidateDataKey(MakeSeekKey([]byte("a"), SeqMax)); !errors.Is(err, base.ErrCorruption) {
		t.Errorf("ValidateDataKey(seek) err = %v, want ErrCorruption", err)
	}
	if _, _, _, err := ValidateSeekKey(MakeInternalKey([]byte("a"), 10, KindSet)); !errors.Is(err, base.ErrCorruption) {
		t.Errorf("ValidateSeekKey(data) err = %v, want ErrCorruption", err)
	}
}
