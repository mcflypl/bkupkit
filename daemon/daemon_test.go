/*
MIT License

Copyright (c) 2026 Jonas Kaninda

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
*/

package daemon

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	for _, e := range []string{"0 1 * * *", "*/10 * * * * *", "@daily", "@every 1h"} {
		if _, err := Parse(e); err != nil {
			t.Errorf("%s: %v", e, err)
		}
	}
	if _, err := Parse("not cron"); err == nil {
		t.Fatal("invalid expression accepted")
	}
}

func TestCheck(t *testing.T) {
	now := time.Now()
	ok := State{StartedAt: now.Add(-time.Hour), LastSuccess: now.Add(-time.Hour), LastStatus: "success", Interval: 3600}
	if err := Check(ok, 0, now); err != nil {
		t.Fatal(err)
	}
	if err := Check(State{LastStatus: "failure", LastError: "boom"}, 0, now); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatal("failed run must be unhealthy")
	}
	stale := State{StartedAt: now.Add(-5 * time.Hour), LastSuccess: now.Add(-5 * time.Hour), LastStatus: "success", Interval: 3600}
	if err := Check(stale, 0, now); err == nil {
		t.Fatal("stale success must be unhealthy")
	}
	fresh := State{StartedAt: now.Add(-time.Minute), Interval: 86400}
	if err := Check(fresh, 0, now); err != nil {
		t.Fatal("before the first run the daemon is healthy:", err)
	}
}

func TestDaemonKeepsRunningAfterFailures(t *testing.T) {
	var runs atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	health := filepath.Join(t.TempDir(), "h.json")
	done := make(chan error, 1)
	go func() {
		done <- Start(ctx, Options{
			Schedule:   "@every 1s",
			HealthFile: health,
			Run: func(context.Context) error {
				if runs.Add(1) == 1 {
					return errors.New("first run fails")
				}
				return nil
			},
		})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for runs.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if runs.Load() < 2 {
		t.Fatal("daemon stopped after a failed run")
	}
	st, err := ReadState(health)
	if err != nil || st.LastStatus != "success" {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestMetrics(t *testing.T) {
	m := NewMetrics()
	m.SetBuild("mysql-bkup", "v2.1.0")
	m.Seed("shop", time.Unix(1_700_000_000, 0), 3*time.Second, 512, 4096)
	scrape := func() string {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		return rec.Body.String()
	}
	body := scrape()
	for _, want := range []string{
		`bkup_build_info{tool="mysql-bkup",version="v2.1.0"} 1`,
		`bkup_last_success_timestamp_seconds{target="shop"} 1.7e+09`,
		`bkup_last_raw_size_bytes{target="shop"} 4096`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("seeded: missing %q in\n%s", want, body)
		}
	}
	if strings.Contains(body, `bkup_last_status{`) {
		t.Errorf("status reported before any run:\n%s", body)
	}

	m.Start("shop")
	if !strings.Contains(scrape(), `bkup_in_progress{target="shop"} 1`) {
		t.Error("in progress not reported")
	}
	m.Observe("shop", Run{Success: true, Duration: 2 * time.Second, Size: 1024, RawSize: 8192})
	m.Observe("shop", Run{Duration: time.Second})
	m.Seed("shop", time.Now().Add(time.Hour), 0, 1, 1)
	m.Retention("shop", 3, nil)
	m.Retention("shop", 0, errors.New("denied"))
	m.SetStored("shop", "s3://b/shop", Stored{Count: 7, Bytes: 7168, Oldest: time.Unix(1_600_000_000, 0)})
	m.CopyFailed("/backup")
	m.skip()
	m.setInterval(30 * time.Minute)
	body = scrape()
	for _, want := range []string{
		`bkup_last_status{target="shop"} 0`,
		`bkup_in_progress{target="shop"} 0`,
		`bkup_last_size_bytes{target="shop"} 1024`,
		`bkup_last_raw_size_bytes{target="shop"} 8192`,
		`bkup_failures_total{target="shop"} 1`,
		`bkup_runs_total{status="success"} 1`,
		`bkup_retention_deleted_total{target="shop"} 3`,
		`bkup_retention_failures_total{target="shop"} 1`,
		`bkup_stored_backups{target="shop",storage="s3://b/shop"} 7`,
		`bkup_oldest_backup_timestamp_seconds{target="shop",storage="s3://b/shop"} 1.6e+09`,
		`bkup_copy_failures_total{storage="/backup"} 1`,
		`bkup_skipped_runs_total 1`,
		`bkup_schedule_interval_seconds 1800`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
	if strings.Contains(body, `bkup_last_size_bytes{target="shop"} 1\n`) {
		t.Error("seed overrode a real run")
	}
}

func TestNilMetricsAreSafe(t *testing.T) {
	var m *Metrics
	m.Start("x")
	m.Observe("x", Run{})
	m.Seed("x", time.Now(), 0, 0, 0)
	m.Retention("x", 1, nil)
	m.SetStored("x", "y", Stored{})
	m.CopyFailed("y")
	m.skip()
	m.setNextRun(time.Now())
	m.setInterval(time.Minute)
	m.SetBuild("t", "v")
}
