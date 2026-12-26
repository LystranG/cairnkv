package memtable

import (
	"math"
	"math/rand/v2"
	"sync/atomic"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
)

// heightProbs 按 p = 1/e 预计算各层晋升阈值（D02 §3.1），只读不变量。
var heightProbs = func() [maxHeight]uint32 {
	var probs [maxHeight]uint32
	p := 1.0
	for i := range maxHeight {
		probs[i] = uint32(float64(math.MaxUint32) * p)
		p /= math.E
	}
	return probs
}()

// skiplist 是单写者、多读者的内部键有序跳表，所有节点都存放在同一块 arena 内。
type skiplist struct {
	arena  *arena
	cmp    base.Comparer
	head   uint32        // 哨兵头节点在 arena 中的偏移
	height atomic.Uint32 // 当前最大有效层高，范围 [1, maxHeight]
	rng    *rand.Rand    // 仅由单写者访问，避免全局可变状态（I-6）
}

func newSkiplist(capacity int, cmp base.Comparer) *skiplist {
	a := newArena(capacity)
	headOff, _ := a.allocNode(maxHeight, 0, 0)
	s := &skiplist{
		arena: a,
		cmp:   cmp,
		head:  headOff,
		rng:   rand.New(rand.NewPCG(0x636169726e6b76, 0x3130313031303130)),
	}
	s.height.Store(1)
	return s
}

func (s *skiplist) randomHeight() int {
	rnd := s.rng.Uint32()
	h := 1
	for h < maxHeight && rnd <= heightProbs[h] {
		h++
	}
	return h
}

// add 插入一条数据键和值，返回本次实际消耗的 arena 字节数。仅由单写者调用。
func (s *skiplist) add(userKey []byte, seq uint64, kind keys.Kind, value []byte) int {
	ikeyLen := len(userKey) + keys.TrailerSize
	h := s.randomHeight()
	off, consumed := s.arena.allocNode(h, ikeyLen, len(value))

	// 写入节点键值字节（节点此时尚未连入跳表，读者不可见）。
	kdst := s.arena.nodeKey(off)
	keys.AppendInternalKey(kdst[:0], userKey, seq, kind)
	if len(value) > 0 {
		copy(s.arena.nodeValue(off), value)
	}

	curHeight := int(s.height.Load())
	top := max(curHeight, h)

	var prev [maxHeight]uint32
	var next [maxHeight]uint32
	p := s.head
	for level := top - 1; level >= 0; level-- {
		for {
			n := s.arena.getNext(p, level)
			if n == 0 || keys.InternalCompare(s.cmp, s.arena.nodeKey(n), kdst) >= 0 {
				prev[level] = p
				next[level] = n
				break
			}
			p = n
		}
	}

	// 先填好新节点自身的全部前向指针，再自底向上发布：
	// 读者只要在高层看到该节点，在更低层也已经连好，且 Go 原子存储建立 happens-before 保证键值可见。
	for level := range h {
		s.arena.setNext(off, level, next[level])
	}
	for level := range h {
		s.arena.setNext(prev[level], level, off)
	}
	if h > curHeight {
		s.height.Store(uint32(h))
	}
	return consumed
}

// findGE 返回第一个满足 InternalCompare(nodeKey, target) >= 0 的节点偏移；不存在返回 0。
func (s *skiplist) findGE(target []byte) uint32 {
	p := s.head
	for level := int(s.height.Load()) - 1; level >= 0; level-- {
		for {
			n := s.arena.getNext(p, level)
			if n == 0 || keys.InternalCompare(s.cmp, s.arena.nodeKey(n), target) >= 0 {
				break
			}
			p = n
		}
	}
	return s.arena.getNext(p, 0)
}

// findLT 返回最后一个严格满足 InternalCompare(nodeKey, target) < 0 的节点偏移；不存在返回 0。
func (s *skiplist) findLT(target []byte) uint32 {
	p := s.head
	for level := int(s.height.Load()) - 1; level >= 0; level-- {
		for {
			n := s.arena.getNext(p, level)
			if n == 0 || keys.InternalCompare(s.cmp, s.arena.nodeKey(n), target) >= 0 {
				break
			}
			p = n
		}
	}
	if p == s.head {
		return 0
	}
	return p
}

// findLast 返回跳表最后一个节点的偏移；空表返回 0。
func (s *skiplist) findLast() uint32 {
	p := s.head
	for level := int(s.height.Load()) - 1; level >= 0; level-- {
		for {
			n := s.arena.getNext(p, level)
			if n == 0 {
				break
			}
			p = n
		}
	}
	if p == s.head {
		return 0
	}
	return p
}
