package model

import (
	"bytes"
	"slices"
)

// kv 表示有序参考模型中的一条活跃键值对。
type kv struct {
	key []byte
	val []byte
}

// OrderedModel 是自建的有序键值参考实现（按字节序升序维护，禁用 Go map）。
type OrderedModel struct {
	items []kv
}

func NewOrderedModel() *OrderedModel {
	return &OrderedModel{}
}

func (m *OrderedModel) Clone() *OrderedModel {
	out := &OrderedModel{items: make([]kv, len(m.items))}
	for i, it := range m.items {
		out.items[i] = kv{
			key: bytes.Clone(it.key),
			val: bytes.Clone(it.val),
		}
	}
	return out
}

func (m *OrderedModel) index(key []byte) (int, bool) {
	return slices.BinarySearchFunc(m.items, key, func(a kv, target []byte) int {
		return bytes.Compare(a.key, target)
	})
}

func (m *OrderedModel) Set(key, val []byte) {
	idx, found := m.index(key)
	if found {
		m.items[idx].val = bytes.Clone(val)
		return
	}
	m.items = slices.Insert(m.items, idx, kv{key: bytes.Clone(key), val: bytes.Clone(val)})
}

func (m *OrderedModel) Delete(key []byte) {
	idx, found := m.index(key)
	if found {
		m.items = slices.Delete(m.items, idx, idx+1)
	}
}

func (m *OrderedModel) Get(key []byte) ([]byte, bool) {
	idx, found := m.index(key)
	if !found {
		return nil, false
	}
	return m.items[idx].val, true
}

// Range 返回半开区间 [lower, upper) 内的有序键值对。lower/upper 为 nil 表示无界。
func (m *OrderedModel) Range(lower, upper []byte) []kv {
	var out []kv
	for _, it := range m.items {
		if lower != nil && bytes.Compare(it.key, lower) < 0 {
			continue
		}
		if upper != nil && bytes.Compare(it.key, upper) >= 0 {
			break
		}
		out = append(out, it)
	}
	return out
}

// SeekGE 返回 [lower, upper) 内第一个键 ≥ target 的条目。
func (m *OrderedModel) SeekGE(target, lower, upper []byte) (kv, bool) {
	for _, it := range m.Range(lower, upper) {
		if bytes.Compare(it.key, target) >= 0 {
			return it, true
		}
	}
	return kv{}, false
}

// SeekLT 返回 [lower, upper) 内最后一个键严格 < target 的条目。
func (m *OrderedModel) SeekLT(target, lower, upper []byte) (kv, bool) {
	var last kv
	found := false
	for _, it := range m.Range(lower, upper) {
		if bytes.Compare(it.key, target) < 0 {
			last = it
			found = true
		} else {
			break
		}
	}
	return last, found
}
