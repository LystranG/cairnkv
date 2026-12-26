package metrics

// Metrics 是引擎的可观测指标快照（SC-65）。M2 / M3 将在此结构上继续增补读/写/空间放大与缓存指标。
type Metrics struct {
	// WALTornTailBytes 是本次 Open 恢复时丢弃的崩溃残尾字节总数（DU §8.3）。
	WALTornTailBytes int64
	// WriteStallCount 是写入停写触发的总次数（DU §3.3）。
	WriteStallCount int64
	// WriteStallNanos 是写入在停写中累计等待的纳秒数（DU §3.3）。
	WriteStallNanos int64
}
