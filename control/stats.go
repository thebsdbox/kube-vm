package control

// DaemonStats uses the same JSON fields as the web statistics API.
type DaemonStats struct {
	State          string  `json:"state"`
	StartedAt      string  `json:"started_at"`
	UptimeSec      int64   `json:"uptime_sec"`
	VMTotal        int     `json:"vm_total"`
	HostCPUPct     float64 `json:"host_cpu_pct"`
	RSSBytes       uint64  `json:"rss_bytes"`
	GoRoutines     int     `json:"go_routines"`
	HeapAllocBytes uint64 `json:"heap_alloc_bytes"`
	HeapObjects    uint64  `json:"heap_objects"`
}

// StatsSnapshot is collected in the daemon, not in the requesting CLI process.
type StatsSnapshot struct {
	Daemon DaemonStats `json:"daemon"`
	VMs    []VMDetails `json:"vms"`
}