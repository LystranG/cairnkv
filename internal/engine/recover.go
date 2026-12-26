package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"

	"github.com/LystranG/cairnkv/internal/base"
	"github.com/LystranG/cairnkv/internal/keys"
	"github.com/LystranG/cairnkv/internal/memtable"
	"github.com/LystranG/cairnkv/internal/wal"
	"github.com/LystranG/cairnkv/vfs"
)

// Open 按 M1 过渡协议 T1–T6 打开或初始化数据目录（DU §13、SC-56、SC-64）。
// Open 返回错误时，必关闭所有已打开的文件并释放 LOCK（DU §8.5）。
//
// durability: define E6
func Open(dir string, cfg Config) (*DB, error) {
	if cfg.Comparer == nil {
		cfg.Comparer = base.DefaultComparer
	}
	if cfg.VFS == nil {
		cfg.VFS = vfs.Default()
	}

	// T1：确保数据目录存在、逐级同步新建父目录（D0），并取得非阻塞独占 LOCK。
	// durability: define T1
	if err := mkdirAllAndSyncParents(cfg.VFS, dir); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(dir, "LOCK")
	lockCloser, err := cfg.VFS.Lock(lockPath)
	if err != nil {
		return nil, fmt.Errorf("cairnkv: lock %s: %w", lockPath, err)
	}

	db, err := openLocked(dir, cfg, lockCloser)
	if err != nil {
		// DU §8.5：Open 失败必须释放 LOCK（其余文件在失败前已关闭）。
		_ = lockCloser.Close()
		return nil, err
	}
	return db, nil
}

// mkdirAllAndSyncParents 创建 dir 及其缺失祖先，并从最深的新建目录起逐级 fsync 父目录，
// 直到最近一个原本就存在的祖先（DU §7 D0、SC-49）。
//
// durability: define D0
func mkdirAllAndSyncParents(fsys vfs.FS, dir string) error {
	clean := filepath.Clean(dir)
	// 记录从 dir 往上所有尚不存在的目录，以便 MkdirAll 后逐级同步它们的父目录。
	var created []string
	cur := clean
	for {
		_, err := fsys.Stat(cur)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		created = append(created, cur)
		parent := parentDir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	if len(created) == 0 {
		return nil
	}
	if err := fsys.MkdirAll(clean, 0o755); err != nil {
		return err
	}
	// 新建目录 d 是其父目录 parent(d) 中的一条目录项，因此对每个新建目录的父目录执行目录 fsync。
	// 若 dir 自身是新建的，同时同步 dir 自身，确保后续创建首个文件前目录节点已就位。
	if err := vfs.SyncDir(fsys, clean); err != nil {
		return err
	}
	for _, d := range created {
		p := parentDir(d)
		if err := vfs.SyncDir(fsys, p); err != nil {
			return err
		}
	}
	return nil
}

func parentDir(p string) string {
	// 同时兼容 POSIX/MemFS 路径。
	parent := filepath.Dir(p)
	if parent == "." && !filepath.IsAbs(p) {
		return path.Dir("/" + filepath.ToSlash(p))
	}
	return parent
}

type walFileEntry struct {
	num  uint64
	name string
}

func openLocked(dir string, cfg Config, lockCloser interface{ Close() error }) (*DB, error) {
	entries, err := cfg.VFS.List(dir)
	if err != nil {
		return nil, err
	}

	// 只识别 FF §6 约定的 *.wal 文件，忽略目录中其他无关文件（如 .DS_Store）。
	var walFiles []walFileEntry
	var maxFileNum uint64
	for _, name := range entries {
		if num, ok := wal.ParseFileName(name); ok {
			walFiles = append(walFiles, walFileEntry{num: num, name: name})
			if num > maxFileNum {
				maxFileNum = num
			}
		}
	}
	slices.SortFunc(walFiles, func(a, b walFileEntry) int {
		switch {
		case a.num < b.num:
			return -1
		case a.num > b.num:
			return 1
		default:
			return 0
		}
	})

	// T2：确定 dbID；若无有效 WAL，则清理唯一残头 WAL 后按新库初始化（创建 000002.wal + D5）。
	// durability: define T2
	if len(walFiles) == 0 {
		return initFreshDB(dir, cfg, lockCloser)
	}

	var (
		hasDBID bool
		dbID    [16]byte
	)
	results := make([]*wal.ReadResult, len(walFiles))

	// T3：按编号升序读取并校验全部 WAL。
	// durability: define T3
	for i, wf := range walFiles {
		isLast := i == len(walFiles)-1
		fullPath := filepath.Join(dir, wf.name)
		f, err := cfg.VFS.Open(fullPath)
		if err != nil {
			return nil, err
		}
		var wantID *[16]byte
		if hasDBID {
			wantID = &dbID
		}
		res, readErr := wal.ReadFile(f, wf.num, wantID, isLast)
		_ = f.Close()
		if readErr != nil {
			return nil, readErr
		}
		if !res.HeaderInvalid && !hasDBID {
			dbID = res.Header.DBID
			hasDBID = true
		}
		results[i] = res
	}

	// 若所有 WAL 均无有效头：此时只能是唯一的最后一个 WAL 文件头无效且判为残尾（非最后已在上面报错）。
	if !hasDBID {
		sole := walFiles[0]
		if err := cfg.VFS.Remove(filepath.Join(dir, sole.name)); err != nil {
			return nil, err
		}
		if err := vfs.SyncDir(cfg.VFS, dir); err != nil {
			return nil, err
		}
		return initFreshDB(dir, cfg, lockCloser)
	}

	// 重放全部记录到内存表，按 INV-9 校验相继批次序号连续性并重建 allocSeq。
	// durability: define INV-9
	var (
		immutables    []*memtable.MemTable
		replayMem     *memtable.MemTable
		hasPrevRec    bool
		prevEndSeq    uint64
		allocSeq      = keys.SeqReservedMax
		tornTailBytes int64
	)

	for i, res := range results {
		wf := walFiles[i]
		for _, rec := range res.Records {
			if hasPrevRec && rec.BaseSeq != prevEndSeq+1 {
				return nil, base.CorruptionErrorf(
					"wal %s: sequence gap/overlap: got base=%d, want %d (INV-9)",
					wf.name, rec.BaseSeq, prevEndSeq+1,
				)
			}
			recFootprint := 0
			for _, e := range rec.Entries {
				recFootprint += memtable.Footprint(len(e.Key), len(e.Value))
			}
			// M1 T3 不执行内存上限：当前重放表装不下时冻结它并开新表（单批超大时按需分配容量）。
			if replayMem == nil || replayMem.RemainingCapacity() < recFootprint {
				if replayMem != nil {
					replayMem.SetState(memtable.StateImmutable)
					immutables = append(immutables, replayMem)
				}
				capSize := max(cfg.MemTableSize, recFootprint)
				replayMem = memtable.New(capSize, wf.num, cfg.Comparer)
			}
			if err := replayMem.Prepare(recFootprint); err != nil {
				return nil, fmt.Errorf("cairnkv: replay prepare: %w", err)
			}
			seq := rec.BaseSeq
			for _, e := range rec.Entries {
				replayMem.Add(e.Key, seq, e.Kind, e.Value)
				seq++
			}
			endSeq := rec.BaseSeq + uint64(len(rec.Entries)) - 1
			prevEndSeq = endSeq
			hasPrevRec = true
			if endSeq > allocSeq {
				allocSeq = endSeq
			}
		}

		if res.HasTornTail {
			tornTailBytes += res.TornBytes
			if cfg.EventListener.Warning != nil {
				cfg.EventListener.Warning(WarningInfo{
					Code:    "wal_torn_tail",
					Message: fmt.Sprintf("discarded %d torn tail bytes at offset %d (%s)", res.TornBytes, res.TornOffset, res.TornReason),
					Path:    filepath.Join(dir, wf.name),
				})
			}
		}
	}
	if replayMem != nil {
		replayMem.SetState(memtable.StateImmutable)
		immutables = append(immutables, replayMem)
	}

	// T4（含 SC-64 修订）：在 T5 创建新 WAL 之前，确保最后一个旧 WAL 成为持久且干净的非最后 WAL（INV-6）。
	//   - 若有残尾且 X == 0：删除空/残头 WAL 并目录 fsync，避免留下 0 字节非最后 WAL；
	//   - 否则（无论有无残尾）：若有 X > 0 残尾先 Truncate(X)，随后一律 Sync + 目录 fsync，
	//     确保 ProcessCrash 恢复场景下尚未 fsync 的文件头或 NoSync 记录先落盘再变成非最后 WAL。
	// durability: define T4
	lastIdx := len(walFiles) - 1
	lastRes := results[lastIdx]
	lastPath := filepath.Join(dir, walFiles[lastIdx].name)
	if lastRes.HasTornTail && lastRes.TornOffset == 0 {
		if err := cfg.VFS.Remove(lastPath); err != nil {
			return nil, err
		}
		if err := vfs.SyncDir(cfg.VFS, dir); err != nil {
			return nil, err
		}
	} else {
		f, err := cfg.VFS.OpenReadWrite(lastPath)
		if err != nil {
			return nil, err
		}
		if lastRes.HasTornTail {
			if err := f.Truncate(lastRes.TornOffset); err != nil {
				_ = f.Close()
				return nil, err
			}
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
		if err := vfs.SyncDir(cfg.VFS, dir); err != nil {
			return nil, err
		}
	}

	// T5：创建新 WAL（文件号 = T2 扫描见到的最大编号 + 1），写头并执行目录 fsync（D5）。
	// durability: define T5
	newNum := maxFileNum + 1
	walWriter, err := createAndSyncWAL(cfg.VFS, dir, newNum, dbID)
	if err != nil {
		return nil, err
	}
	activeMem := memtable.New(cfg.MemTableSize, newNum, cfg.Comparer)
	return newOpenDB(dir, cfg, lockCloser, dbID, newNum+1, allocSeq, walWriter, activeMem, immutables, tornTailBytes), nil
}

func initFreshDB(dir string, cfg Config, lockCloser interface{ Close() error }) (*DB, error) {
	var dbID [16]byte
	if cfg.TestDBID != nil {
		dbID = *cfg.TestDBID
	} else if _, err := rand.Read(dbID[:]); err != nil {
		return nil, fmt.Errorf("cairnkv: generate dbID: %w", err)
	}
	const firstWALNum uint64 = 2
	walWriter, err := createAndSyncWAL(cfg.VFS, dir, firstWALNum, dbID)
	if err != nil {
		return nil, err
	}
	activeMem := memtable.New(cfg.MemTableSize, firstWALNum, cfg.Comparer)
	return newOpenDB(dir, cfg, lockCloser, dbID, firstWALNum+1, keys.SeqReservedMax, walWriter, activeMem, nil, 0), nil
}

// createAndSyncWAL 创建新 WAL、写入 48 字节文件头并同步目录（DU §7 D5）。
// durability: define D5
func createAndSyncWAL(fsys vfs.FS, dir string, fileNum uint64, dbID [16]byte) (*wal.Writer, error) {
	walPath := filepath.Join(dir, wal.FormatFileName(fileNum))
	f, err := fsys.Create(walPath)
	if err != nil {
		return nil, err
	}
	w, err := wal.NewWriter(f, fileNum, dbID)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := vfs.SyncDir(fsys, dir); err != nil {
		_ = w.Close()
		return nil, err
	}
	return w, nil
}

func newOpenDB(
	dir string,
	cfg Config,
	lockCloser interface{ Close() error },
	dbID [16]byte,
	nextFileNum uint64,
	allocSeq uint64,
	walWriter *wal.Writer,
	activeMem *memtable.MemTable,
	immutables []*memtable.MemTable,
	tornTailBytes int64,
) *DB {
	bgCtx, bgCancel := context.WithCancel(context.Background())
	db := &DB{
		dir:         dir,
		cfg:         cfg,
		dbID:        dbID,
		lockCloser:  lockCloser,
		allocSeq:    allocSeq,
		nextFileNum: nextFileNum,
		walWriter:   walWriter,
		activeMem:   activeMem,
		immutables:  immutables,
		snapshots:   make(map[uint64]*Snapshot),
		stallCh:     make(chan struct{}),
		bgCtx:       bgCtx,
		bgCancel:    bgCancel,
	}
	db.state.Store(uint32(stateRunning))
	db.visibleSeq.Store(allocSeq)
	db.walTornTailBytes.Store(tornTailBytes)
	db.installReadStateLocked(newReadState(activeMem, immutables))
	return db
}
