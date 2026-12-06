package cli

import (
	"bytes"
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkaninda/bkupkit/daemon"
	"github.com/jkaninda/bkupkit/enginetest"
)

func scrape(m *daemon.Metrics) string {
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	return rec.Body.String()
}

func TestRunsFeedMetricsAndRestartSeedsThem(t *testing.T) {
	store := t.TempDir()
	t.Setenv("STORAGE_PATH", store)
	t.Setenv("DB_NAME", "shop")
	t.Setenv("TEMPLATES_DIR", "")
	t.Setenv("BACKUP_RETENTION_COUNT", "1")
	var out bytes.Buffer
	a := &App{Engine: &enginetest.Fake{Size: 100}, Version: "test", Out: &out}
	cmd, _, err := a.Command().Find([]string{"backup"})
	if err != nil {
		t.Fatal(err)
	}
	cmd.SetContext(context.Background())
	s, err := a.load(cmd)
	if err != nil {
		t.Fatal(err)
	}
	jobs, _, err := s.jobs()
	if err != nil {
		t.Fatal(err)
	}
	m := daemon.NewMetrics()
	for i := 0; i < 2; i++ {
		if _, err := s.runBackups(context.Background(), jobs, m); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
	}
	body := scrape(m)
	storage := filepath.Clean(store)
	for _, want := range []string{
		`bkup_last_status{target="shop"} 1`,
		`bkup_retention_deleted_total{target="shop"} 1`,
		`bkup_stored_backups{target="shop",storage="` + storage + `"} 1`,
		`bkup_in_progress{target="shop"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}

	restarted := daemon.NewMetrics()
	s.seedMetrics(context.Background(), jobs, restarted)
	body = scrape(restarted)
	if strings.Contains(body, `bkup_last_success_timestamp_seconds{target="shop"} 0`) || !strings.Contains(body, `bkup_last_success_timestamp_seconds{target="shop"}`) {
		t.Errorf("last success not seeded:\n%s", body)
	}
	if !strings.Contains(body, `bkup_stored_backups{target="shop",storage="`+storage+`"} 1`) {
		t.Errorf("stored not seeded:\n%s", body)
	}
}
