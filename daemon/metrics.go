package daemon

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Metrics is a tiny Prometheus text-format registry (no dependency). Every
// method is safe on a nil *Metrics, which one-off runs pass.
type Metrics struct {
	mu        sync.Mutex
	tool      string
	version   string
	targets   map[string]*targetMetrics
	stored    map[storedKey]Stored
	copyFails map[string]float64
	runs      map[string]float64
	skipped   float64
	nextRun   time.Time
	interval  time.Duration
}

type targetMetrics struct {
	ran                               bool // a run finished in this process
	inProgress                        bool
	success                           bool
	lastRun, lastSuccess              time.Time
	duration                          time.Duration
	size, rawSize                     int64
	failures, retDeleted, retFailures float64
}

type storedKey struct{ target, storage string }

// Stored describes the backups of one target kept in one storage.
type Stored struct {
	Count  int
	Bytes  int64
	Oldest time.Time
}

// Run is the outcome of one target's backup.
type Run struct {
	Success  bool
	Duration time.Duration
	Size     int64
	RawSize  int64
}

// NewMetrics returns an empty registry.
func NewMetrics() *Metrics {
	return &Metrics{
		targets: map[string]*targetMetrics{}, stored: map[storedKey]Stored{},
		copyFails: map[string]float64{}, runs: map[string]float64{},
	}
}

// SetBuild records the tool and its version for bkup_build_info.
func (m *Metrics) SetBuild(tool, version string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tool, m.version = tool, version
}

func (m *Metrics) target(name string) *targetMetrics {
	t := m.targets[name]
	if t == nil {
		t = &targetMetrics{}
		m.targets[name] = t
	}
	return t
}

// Start marks a target's backup as running.
func (m *Metrics) Start(target string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.target(target).inProgress = true
}

// Observe records one target's backup.
func (m *Metrics) Observe(target string, r Run) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.target(target)
	now := time.Now()
	t.ran, t.inProgress, t.success = true, false, r.Success
	t.lastRun, t.duration = now, r.Duration
	if r.Success {
		t.lastSuccess, t.size, t.rawSize = now, r.Size, r.RawSize
		m.runs["success"]++
	} else {
		t.failures++
		m.runs["failure"]++
	}
}

// Seed restores the last success of a target from the backup index after a
// restart, so the time since the last backup is known before the first run.
// It never overrides a run of this process.
func (m *Metrics) Seed(target string, completed time.Time, d time.Duration, size, rawSize int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.target(target)
	if t.ran || !completed.After(t.lastSuccess) {
		return
	}
	t.lastSuccess, t.duration, t.size, t.rawSize = completed, d, size, rawSize
}

// Retention records a retention pass of a target.
func (m *Metrics) Retention(target string, deleted int, err error) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.target(target)
	t.retDeleted += float64(deleted)
	if err != nil {
		t.retFailures++
	}
}

// SetStored records what a storage holds for a target.
func (m *Metrics) SetStored(target, storage string, s Stored) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stored[storedKey{target, storage}] = s
}

// CopyFailed counts a failed copy to an extra storage.
func (m *Metrics) CopyFailed(storage string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.copyFails[storage]++
}

func (m *Metrics) skip() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.skipped++
}

func (m *Metrics) setNextRun(t time.Time) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextRun = t
}

func (m *Metrics) setInterval(d time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.interval = d
}

func ts(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return float64(t.UnixMilli()) / 1000
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func (m *Metrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	m.write(w)
}

func (m *Metrics) write(w io.Writer) {
	head := func(name, help, typ string) {
		_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	line := func(name string, v float64, labels ...string) {
		var b strings.Builder
		for i := 0; i+1 < len(labels); i += 2 {
			if b.Len() > 0 {
				b.WriteByte(',')
			}
			b.WriteString(labels[i] + "=" + strconv.Quote(labels[i+1]))
		}
		if b.Len() > 0 {
			_, _ = fmt.Fprintf(w, "%s{%s} %g\n", name, b.String(), v)
			return
		}
		_, _ = fmt.Fprintf(w, "%s %g\n", name, v)
	}

	if m.version != "" {
		head("bkup_build_info", "Tool and version of the backup daemon.", "gauge")
		line("bkup_build_info", 1, "tool", m.tool, "version", m.version)
	}

	names := make([]string, 0, len(m.targets))
	for k := range m.targets {
		names = append(names, k)
	}
	sort.Strings(names)
	perTarget := func(name, help, typ string, only func(*targetMetrics) bool, get func(*targetMetrics) float64) {
		head(name, help, typ)
		for _, n := range names {
			if t := m.targets[n]; only == nil || only(t) {
				line(name, get(t), "target", n)
			}
		}
	}
	ran := func(t *targetMetrics) bool { return t.ran }
	perTarget("bkup_last_run_timestamp_seconds", "Time of the last backup attempt.", "gauge", ran, func(t *targetMetrics) float64 { return ts(t.lastRun) })
	perTarget("bkup_last_status", "Outcome of the last backup attempt (1 = success, 0 = failure).", "gauge", ran, func(t *targetMetrics) float64 { return b2f(t.success) })
	perTarget("bkup_last_success_timestamp_seconds", "Time of the last successful backup.", "gauge", nil, func(t *targetMetrics) float64 { return ts(t.lastSuccess) })
	perTarget("bkup_last_duration_seconds", "Duration of the last backup.", "gauge", nil, func(t *targetMetrics) float64 { return t.duration.Seconds() })
	perTarget("bkup_last_size_bytes", "Stored size of the last successful backup.", "gauge", nil, func(t *targetMetrics) float64 { return float64(t.size) })
	perTarget("bkup_last_raw_size_bytes", "Size of the last successful backup before compression and encryption.", "gauge", nil, func(t *targetMetrics) float64 { return float64(t.rawSize) })
	perTarget("bkup_in_progress", "1 while a backup of the target is running.", "gauge", nil, func(t *targetMetrics) float64 { return b2f(t.inProgress) })
	perTarget("bkup_failures_total", "Failed backups.", "counter", nil, func(t *targetMetrics) float64 { return t.failures })
	perTarget("bkup_retention_deleted_total", "Backups deleted by retention.", "counter", nil, func(t *targetMetrics) float64 { return t.retDeleted })
	perTarget("bkup_retention_failures_total", "Retention passes that failed.", "counter", nil, func(t *targetMetrics) float64 { return t.retFailures })

	head("bkup_runs_total", "Backups by status.", "counter")
	for _, s := range []string{"success", "failure"} {
		line("bkup_runs_total", m.runs[s], "status", s)
	}

	keys := make([]storedKey, 0, len(m.stored))
	for k := range m.stored {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].target != keys[j].target {
			return keys[i].target < keys[j].target
		}
		return keys[i].storage < keys[j].storage
	})
	perStorage := func(name, help string, get func(Stored) float64) {
		head(name, help, "gauge")
		for _, k := range keys {
			line(name, get(m.stored[k]), "target", k.target, "storage", k.storage)
		}
	}
	perStorage("bkup_stored_backups", "Backups kept in the storage, from the backup index.", func(s Stored) float64 { return float64(s.Count) })
	perStorage("bkup_stored_bytes", "Total size of the backups kept in the storage.", func(s Stored) float64 { return float64(s.Bytes) })
	perStorage("bkup_oldest_backup_timestamp_seconds", "Time of the oldest backup kept in the storage.", func(s Stored) float64 { return ts(s.Oldest) })

	storages := make([]string, 0, len(m.copyFails))
	for k := range m.copyFails {
		storages = append(storages, k)
	}
	sort.Strings(storages)
	head("bkup_copy_failures_total", "Failed copies to extra storages.", "counter")
	for _, s := range storages {
		line("bkup_copy_failures_total", m.copyFails[s], "storage", s)
	}

	head("bkup_skipped_runs_total", "Scheduled runs skipped because the previous one was still running.", "counter")
	line("bkup_skipped_runs_total", m.skipped)
	if m.interval > 0 {
		head("bkup_schedule_interval_seconds", "Estimated period of the cron schedule.", "gauge")
		line("bkup_schedule_interval_seconds", m.interval.Seconds())
	}
	if !m.nextRun.IsZero() {
		head("bkup_next_run_timestamp_seconds", "Time of the next scheduled run.", "gauge")
		line("bkup_next_run_timestamp_seconds", ts(m.nextRun))
	}
}
