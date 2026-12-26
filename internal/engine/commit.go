package engine

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
	"github.com/LystranG/cairnkv/internal/memtable"
	"github.com/LystranG/cairnkv/internal/wal"
	"github.com/LystranG/cairnkv/vfs"
)

// writeReq 代表 FIFO 提交队列中的一个写入者或 Flush() 特殊写入者（DU §3）。
type writeReq struct {
	entries    []wal.Entry
	isFlush    bool
	syncMode   SyncMode
	onStall    StallMode
	footprint  int
	encodedLen int

	turn      chan struct{} // 轮到本请求担任 leader 时关闭
	done      chan struct{} // 本请求结果已就绪时关闭
	completed bool          // 仅在 queueMu 下读写，避免 Close 与 leader 重复关闭 done
	err       error
}

// Apply 按组提交管线 L1–L11 原子写入一个批次（DU §2.4、§3.1）。
//
// durability: define INV-8
func (db *DB) Apply(b *Batch, o *WriteOptions) error {
	// durability: define L1
	syncMode, onStall, err := db.resolveWriteOptions(o)
	if err != nil {
		return err
	}
	if err := db.checkUsable(); err != nil {
		return err
	}
	if b == nil || b.Count() == 0 {
		// 空批次直接返回 nil，不分配序号，不写 WAL（SC-30、DU §2.5）。
		return nil
	}
	if b.maxKeyLen > MaxKeySize {
		return fmt.Errorf("%w: key length %d exceeds limit %d", base.ErrKeyTooLarge, b.maxKeyLen, MaxKeySize)
	}
	maxBatchFootprint := db.cfg.MemTableSize / 2
	if b.footprint > maxBatchFootprint {
		return fmt.Errorf("%w: batch footprint %d exceeds MemTableSize/2 (%d)", base.ErrBatchTooLarge, b.footprint, maxBatchFootprint)
	}

	entries := b.cloneEntries()
	req := &writeReq{
		entries:    entries,
		syncMode:   syncMode,
		onStall:    onStall,
		footprint:  b.footprint,
		encodedLen: estimateEncodedRecordLen(entries),
		turn:       make(chan struct{}),
		done:       make(chan struct{}),
	}
	return db.enqueueAndCommit(req)
}

// Flush 以「不带数据的特殊写入者」身份进入同一个 FIFO 队列（DU §3.5）。
// 在 M1 过渡实现（T6）中，Flush 只对非空活跃表执行 W1–W4 轮换，不刷盘、不删 WAL。
func (db *DB) Flush() error {
	req := &writeReq{
		isFlush:  true,
		syncMode: SyncGroupCommit,
		onStall:  StallBlock,
		turn:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	return db.enqueueAndCommit(req)
}

func (db *DB) resolveWriteOptions(o *WriteOptions) (SyncMode, StallMode, error) {
	mode := db.cfg.SyncMode
	onStall := StallBlock
	if o != nil {
		if o.Sync > NoSync {
			return 0, 0, fmt.Errorf("%w: WriteOptions.Sync = %d is out of range", base.ErrInvalidOptions, o.Sync)
		}
		if o.Sync != SyncDefault {
			mode = o.Sync
		}
		if o.OnStall > StallReturnError {
			return 0, 0, fmt.Errorf("%w: WriteOptions.OnStall = %d is out of range", base.ErrInvalidOptions, o.OnStall)
		}
		onStall = o.OnStall
	}
	return mode, onStall, nil
}

func estimateEncodedRecordLen(entries []wal.Entry) int {
	n := 12 // base(8) + count(4)
	for _, e := range entries {
		n += 1 + 5 + len(e.Key)
		if e.Kind == keys.KindSet {
			n += 5 + len(e.Value)
		}
	}
	return n
}

func completeLocked(req *writeReq, err error) {
	if !req.completed {
		req.completed = true
		req.err = err
		close(req.done)
	}
}

func (db *DB) enqueueAndCommit(req *writeReq) error {
	// durability: define L2
	db.queueMu.Lock()
	if err := db.checkEnqueueStateLocked(req.onStall); err != nil {
		db.queueMu.Unlock()
		return err
	}
	db.queue = append(db.queue, req)
	isLeader := db.leader == nil && len(db.queue) == 1
	if isLeader {
		db.leader = req
	}
	db.queueMu.Unlock()

	if !isLeader {
		select {
		case <-req.done:
			return req.err
		case <-req.turn:
			// 再次确认未被 Close 或上一任 leader 提前结束。
			db.queueMu.Lock()
			if req.completed {
				err := req.err
				db.queueMu.Unlock()
				return err
			}
			db.leader = req
			db.queueMu.Unlock()
		}
	}
	return db.runLeader(req)
}

func (db *DB) checkEnqueueStateLocked(onStall StallMode) error {
	switch engineState(db.state.Load()) {
	case stateClosed:
		return base.ErrClosed
	case statePoisoned:
		if db.poisonErr != nil {
			return db.poisonErr
		}
		return base.ErrEnginePoisoned
	}
	if db.stalled && onStall == StallReturnError {
		return base.ErrWriteStall
	}
	return nil
}

// runLeader 代表队首执行 L3–L11，并在退出时把队首交接给下一个等待者。
func (db *DB) runLeader(self *writeReq) error {
	for {
		// durability: define L3
		db.queueMu.Lock()
		if engineState(db.state.Load()) == stateClosed {
			db.failQueueLocked(base.ErrClosed)
			db.leader = nil
			db.queueMu.Unlock()
			return base.ErrClosed
		}
		if engineState(db.state.Load()) == statePoisoned {
			err := db.poisonErr
			if err == nil {
				err = base.ErrEnginePoisoned
			}
			// durability: define E2
			db.failQueueLocked(err)
			db.leader = nil
			db.queueMu.Unlock()
			return err
		}

		// L4：确定目标内存表与本组容量上限。
		// durability: define L4
		needRotate, targetCap := db.determineTargetMem(self)

		// 按 §3.2 组建本组（含 INV-4）。
		group := db.buildGroupLocked(self, targetCap)

		// L5：停写判定（SC-54）。M1 中 T6 不触发 ST-1，但保留完整 L5 停写等待与立即拒绝逻辑。
		// durability: define L5
		if db.stalled {
			selfRejected := db.ejectStallReturnErrorsLocked(group, self)
			if selfRejected {
				db.handOffLeaderLocked()
				db.queueMu.Unlock()
				return base.ErrWriteStall
			}
			db.writeStallCount.Add(1)
			stallStart := time.Now()
			waitCh := db.stallCh
			db.queueMu.Unlock()

			<-waitCh
			db.writeStallNanos.Add(time.Since(stallStart).Nanoseconds())
			continue // 唤醒后回到 L3 重查关闭、毒化并重新组建
		}

		// 正式进入 L6：把本组从等待队列摘出并标记 inFlight，之后释放 queueMu 以便新写入继续入队。
		db.queue = db.queue[len(group):]
		db.inFlight = true
		db.inFlightDone = make(chan struct{})
		db.queueMu.Unlock()

		return db.commitGroup(self, group, needRotate)
	}
}

func (db *DB) determineTargetMem(leader *writeReq) (needRotate bool, targetCap int) {
	if leader.isFlush {
		return false, db.cfg.MemTableSize
	}
	rem := db.activeMem.RemainingCapacity()
	if leader.footprint <= rem {
		return false, rem
	}
	return true, db.cfg.MemTableSize
}

// buildGroupLocked 按 DU §3.2 的五条规则组建本组；调用方持有 queueMu。
// durability: define INV-4
func (db *DB) buildGroupLocked(leader *writeReq, targetCap int) []*writeReq {
	if leader.isFlush {
		return []*writeReq{leader}
	}
	group := make([]*writeReq, 1, len(db.queue))
	group[0] = leader

	// 规则 1：SyncAlways 只能独占一组（AP-2）。
	if leader.syncMode == SyncAlways {
		return group
	}
	groupSync := leader.syncMode != NoSync
	maxWALBytes := 1 << 20
	if leader.encodedLen <= 128<<10 {
		maxWALBytes = leader.encodedLen + (128 << 10)
	}
	walBytes := leader.encodedLen
	footprint := leader.footprint

	for i := 1; i < len(db.queue); i++ {
		cand := db.queue[i]
		// 规则 5：Flush 特殊写入者必须独占一组。
		if cand.isFlush {
			break
		}
		// 规则 1：SyncAlways 必须独占一组。
		if cand.syncMode == SyncAlways {
			break
		}
		// 规则 2（INV-4）：组长是 NoSync 时不得吸收要求同步的等待者；反方向允许。
		if !groupSync && cand.syncMode != NoSync {
			break
		}
		// 规则 3：WAL 编码字节上限。
		if walBytes+cand.encodedLen > maxWALBytes {
			break
		}
		// 规则 4：目标内存表容量上限。
		if footprint+cand.footprint > targetCap {
			break
		}
		group = append(group, cand)
		walBytes += cand.encodedLen
		footprint += cand.footprint
	}
	return group
}

// ejectStallReturnErrorsLocked 在停写期间把本组内 StallReturnError 的成员踢出队列。
// 返回 leader 自身是否被踢出。调用方持有 queueMu。
func (db *DB) ejectStallReturnErrorsLocked(group []*writeReq, leader *writeReq) bool {
	inGroup := make(map[*writeReq]bool, len(group))
	for _, r := range group {
		inGroup[r] = true
	}
	kept := db.queue[:0]
	leaderRejected := false
	for _, r := range db.queue {
		if inGroup[r] && r.onStall == StallReturnError {
			if r == leader {
				leaderRejected = true
			}
			completeLocked(r, base.ErrWriteStall)
			continue
		}
		kept = append(kept, r)
	}
	db.queue = kept
	return leaderRejected
}

func (db *DB) failQueueLocked(err error) {
	for _, r := range db.queue {
		completeLocked(r, err)
	}
	db.queue = db.queue[:0]
}

// handOffLeaderLocked 清空当前 leader 并唤醒新队首（若有）。调用方持有 queueMu。
func (db *DB) handOffLeaderLocked() {
	db.leader = nil
	if len(db.queue) > 0 {
		db.leader = db.queue[0]
		close(db.queue[0].turn)
	}
}

func (db *DB) commitGroup(leader *writeReq, group []*writeReq, needRotate bool) error {
	var (
		groupErr    error
		info        CommitGroupInfo
		targetMem   *memtable.MemTable
		hasWriteRef bool
	)

	// Flush 特殊写入者：在 M1（T6）下若活跃表非空则执行 W1–W4 轮换，否则什么也不做。
	if leader.isFlush {
		if !db.activeMem.Empty() {
			groupErr = db.rotateWAL()
		}
		return db.finishGroup(leader, group, nil, false, info, groupErr, false)
	}

	// L6：必要时轮换 WAL（W1–W4），在目标内存表预留空间（INV-3），取得 writerRef（INV-2）。
	// durability: define L6
	if needRotate {
		if err := db.rotateWAL(); err != nil {
			groupErr = err
			return db.finishGroup(leader, group, nil, false, info, groupErr, true)
		}
	}
	targetMem = db.activeMem
	groupFootprint := 0
	var totalOps uint64
	for _, r := range group {
		groupFootprint += r.footprint
		totalOps += uint64(len(r.entries))
	}
	if err := targetMem.Prepare(groupFootprint); err != nil {
		// L4 与 §3.2 已保证预留不会失败；此处失败属于实现缺陷。
		panic(fmt.Sprintf("engine: INV-3 violated: memtable.Prepare(%d) failed: %v", groupFootprint, err))
	}
	targetMem.RefWriter()
	hasWriteRef = true

	// L7：分配连续序号；越界则整组返回 ErrSequenceExhausted（尚未写 WAL，满足 INV-8）。
	// durability: define L7
	if totalOps > keys.SeqMaxUser-db.allocSeq {
		groupErr = base.ErrSequenceExhausted
		return db.finishGroup(leader, group, targetMem, hasWriteRef, info, groupErr, true)
	}
	firstSeq := db.allocSeq + 1
	lastSeq := db.allocSeq + totalOps
	db.allocSeq = lastSeq
	info.FirstSeq = firstSeq
	info.LastSeq = lastSeq
	info.Batches = len(group)

	if !db.seqWarnEmitted && db.allocSeq >= keys.SeqWarnThreshold {
		db.seqWarnEmitted = true
		db.emitWarning(WarningInfo{
			Code:    "sequence_near_exhaustion",
			Message: fmt.Sprintf("sequence number reached %d (>= 90%% of 2^56)", db.allocSeq),
		})
	}

	// L8：逐批次编码成 WAL 逻辑记录并 write() 进内核（AP-3）。
	// durability: define L8
	curSeq := firstSeq
	var recBuf []byte
	for _, r := range group {
		var err error
		recBuf, err = wal.EncodeRecord(recBuf[:0], curSeq, r.entries)
		if err != nil {
			groupErr = db.poisonWALWrite(err)
			return db.finishGroup(leader, group, targetMem, hasWriteRef, info, groupErr, true)
		}
		n, err := db.walWriter.Append(recBuf)
		if err != nil {
			groupErr = db.poisonWALWrite(err)
			return db.finishGroup(leader, group, targetMem, hasWriteRef, info, groupErr, true)
		}
		info.WALBytes += n
		curSeq += uint64(len(r.entries))
	}
	// durability: define AP-3
	if err := db.walWriter.Flush(); err != nil {
		groupErr = db.poisonWALWrite(err)
		return db.finishGroup(leader, group, targetMem, hasWriteRef, info, groupErr, true)
	}

	// L9：本组要求同步时 fsync WAL（AP-1 / AP-2），失败则毒化且绝不应用到内存表（INV-7）。
	// durability: define L9
	wantSync := leader.syncMode != NoSync
	if wantSync {
		if db.beforeSyncHook != nil {
			db.beforeSyncHook()
		}
		syncStart := time.Now()
		// durability: define AP-1
		// durability: define AP-2
		if err := db.walWriter.Sync(); err != nil {
			info.SyncDuration = time.Since(syncStart)
			groupErr = db.poisonSync(err)
			return db.finishGroup(leader, group, targetMem, hasWriteRef, info, groupErr, true)
		}
		info.Synced = true
		info.SyncDuration = time.Since(syncStart)
	}

	// L10：按序号把本组全部批次应用到内存表，随后原子推进 visibleSeq（INV-7）。
	// durability: define L10
	// durability: define INV-7
	applySeq := firstSeq
	for _, r := range group {
		for _, e := range r.entries {
			targetMem.Add(e.Key, applySeq, e.Kind, e.Value)
			applySeq++
		}
	}
	db.visibleSeq.Store(lastSeq)

	return db.finishGroup(leader, group, targetMem, hasWriteRef, info, nil, true)
}

// finishGroup 执行 L11：归还 writerRef、同步发出 CommitGroup 事件、唤醒本组全部写入者并交接队首。
// durability: define L11
func (db *DB) finishGroup(
	leader *writeReq,
	group []*writeReq,
	targetMem *memtable.MemTable,
	hasWriteRef bool,
	info CommitGroupInfo,
	groupErr error,
	emitEvent bool,
) error {
	if hasWriteRef && targetMem != nil {
		targetMem.UnrefWriter()
	}
	if emitEvent && db.cfg.EventListener.CommitGroup != nil {
		info.Err = groupErr
		db.cfg.EventListener.CommitGroup(info)
	}

	db.queueMu.Lock()
	for _, r := range group {
		completeLocked(r, groupErr)
	}
	db.inFlight = false
	if db.inFlightDone != nil {
		close(db.inFlightDone)
		db.inFlightDone = nil
	}
	db.handOffLeaderLocked()
	db.queueMu.Unlock()

	return groupErr
}

// rotateWAL 执行 W1–W4：同步旧 WAL（INV-6）、创建新 WAL、目录 fsync（D5）、切换内存表与 readState。
// M1（T6）中 immutable 表永不刷盘、旧 WAL 永不删除。
func (db *DB) rotateWAL() error {
	// W1：旧 WAL 必须先写出缓冲并 fsync 完成（INV-6），保证非最后 WAL 永无崩溃残尾。
	// durability: define W1
	// durability: define INV-6
	if err := db.walWriter.Sync(); err != nil {
		return db.poisonSync(err)
	}
	if err := db.walWriter.Close(); err != nil {
		return db.poisonWALWrite(err)
	}

	// W2：分配新文件号、创建新 WAL 并写入 48 字节文件头。
	// durability: define W2
	newNum := db.nextFileNum
	db.nextFileNum++
	newPath := filepath.Join(db.dir, wal.FormatFileName(newNum))
	f, err := db.cfg.VFS.Create(newPath)
	if err != nil {
		return db.poisonWALWrite(err)
	}
	newWriter, err := wal.NewWriter(f, newNum, db.dbID)
	if err != nil {
		_ = f.Close()
		return db.poisonWALWrite(err)
	}

	// W3：新 WAL 目录项必须在其承载第一个确认前持久（D5）。
	// durability: define W3
	if err := vfs.SyncDir(db.cfg.VFS, db.dir); err != nil {
		_ = newWriter.Close()
		return db.poisonSync(err)
	}

	// W4：持 versionMu 切换活跃表与 readState；旧表转为 immutable（M1 T6 不入刷盘）。
	// durability: define W4
	// durability: define T6
	newMem := memtable.New(db.cfg.MemTableSize, newNum, db.cfg.Comparer)
	db.versionMu.Lock()
	oldMem := db.activeMem
	oldMem.SetState(memtable.StateImmutable)
	db.immutables = append(db.immutables, oldMem)
	db.activeMem = newMem
	db.walWriter = newWriter
	db.installReadStateLocked(newReadState(db.activeMem, db.immutables))
	db.versionMu.Unlock()
	return nil
}
