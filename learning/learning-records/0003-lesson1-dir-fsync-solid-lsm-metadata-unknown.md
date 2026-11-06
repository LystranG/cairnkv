# 第 1 课：目录 fsync 已掌握；MANIFEST 等 LSM 元数据概念尚未建立

用户掌握了"rename / 新建改的是父目录内容，要 fsync 目录才持久"，测验全对。他还独立写出了"SST 先 fsync、目录 fsync、再写 MANIFEST"的顺序（即 D3），虽然当时并不知道 D3 这个名字。但是"MANIFEST / 标记文件是什么"还没有概念：第 1 课作业第 1 题默认他知道，他因此卡住，第 2 题也随之放弃。

**Evidence**（2026-11-06 补交）：
- 第 1 课测验 6/6。
- 默写："rename 写的是目录的文件描述数据，可能只在页缓存，fsync 目录后才落盘"。核心正确。漏了两点："rename 对崩溃原子"，以及"rename 不对 tmp 内容负责，所以要先 fsync(tmp)"。另外用"文件描述数据"代替了"目录项"。
- 作业 3 答"页缓存未写盘的窗口，可能靠日志兜底"。窗口说得笼统。兜底答错：靠的是下一次写 MANIFEST 时的 `SyncDirIfManifest`，WAL 管不了"当前是哪个 MANIFEST"。

**Implications**：
- 课里不要直接引用仓库内部编号（S1–S6、iter-15、D3 等）而不解释。用到 LSM 组件（MANIFEST、VersionEdit、SST）时，先用一两句话说清它是什么，直到第 7 课建立全景。
- "日志兜底"可能是一个泛化的直觉：把 WAL 当成万能恢复手段。第 7、12 课要明确 WAL 能恢复什么（数据写入）、不能恢复什么（文件集合、当前 MANIFEST）。
- 第 3 课的间隔复习加一题：rename 原子性管什么、不管什么（tmp 内容），以检验漏掉的那一点。
- "目录项（directory entry）"一词要在后续课里坚持使用，等用户能正确使用后收入 GLOSSARY。
