package retention

import (
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	ok := map[string]string{
		"":                                       "",
		"30d:all":                                "30d:all",
		" 30D:All , 1y:daily ,forever:monthly ":  "30d:all,1y:daily,forever:monthly",
		"48h:all,2w:hourly,6m:weekly,5y:monthly": "48h:all,2w:hourly,6m:weekly,5y:monthly",
		"forever:daily":                          "forever:daily",
		"30d:all,2m:daily":                       "30d:all,2m:daily",
		"7d:daily,1y:daily":                      "7d:daily,1y:daily",
		"30d:all,1y:daily,5y:monthly,forever:yearly": "30d:all,1y:daily,5y:monthly,forever:yearly",
	}
	for in, want := range ok {
		p, err := Parse(in)
		if err != nil {
			t.Errorf("Parse(%q): %v", in, err)
			continue
		}
		if got := p.String(); got != want {
			t.Errorf("Parse(%q) = %q, want %q", in, got, want)
		}
	}
	bad := map[string]string{
		"30d":                       "AGE:GRAIN",
		"30d:sometimes":             "grain must be one of",
		"30x:all":                   "followed by h, d, w, m or y",
		"0d:all":                    "positive",
		"-3d:all":                   "positive",
		"1y:daily,30d:all":          "must be older",
		"30d:all,30d:daily":         "must be older",
		"forever:monthly,10y:daily": "forever must be the last",
		"30d:daily,1y:all":          "keeps more than the younger",
		"30d:all,,1y:daily":         "AGE:GRAIN",
	}
	for in, want := range bad {
		if _, err := Parse(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) error = %v, want %q", in, err, want)
		}
	}
}

func warsaw(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	return loc
}

// halfHourly returns backups every 30 minutes over days, newest first.
func halfHourly(now time.Time, days int) []time.Time {
	var out []time.Time
	for at := now; at.After(now.AddDate(0, 0, -days)); at = at.Add(-30 * time.Minute) {
		out = append(out, at)
	}
	return out
}

func kept(times []time.Time, ds []Decision) []time.Time {
	var out []time.Time
	for i, d := range ds {
		if d.Keep {
			out = append(out, times[i])
		}
	}
	return out
}

func TestDecideThinsHalfHourlyDumps(t *testing.T) {
	loc := warsaw(t)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, loc)
	p, _ := Parse("30d:all,1y:daily,forever:monthly")
	times := halfHourly(now, 500)
	ds := p.Decide(times, now, loc)

	recent, daily, monthly := 0, map[string]int{}, map[string]int{}
	for i, at := range times {
		d := ds[i]
		switch {
		case !at.Before(now.AddDate(0, 0, -30)):
			if !d.Keep {
				t.Fatalf("%s within 30d deleted: %s", at, d.Reason)
			}
			recent++
		case !at.Before(now.AddDate(-1, 0, 0)):
			if d.Keep {
				daily[at.Format("2006-01-02")]++
				if at.Format("15:04") != "23:30" && at.Format("2006-01-02") != now.AddDate(0, 0, -30).Format("2006-01-02") {
					t.Errorf("daily tier kept %s, want the last dump of the day", at)
				}
			}
		default:
			if d.Keep {
				monthly[at.Format("2006-01")]++
			}
		}
	}
	if recent != 30*48+1 {
		t.Errorf("recent kept = %d", recent)
	}
	for day, n := range daily {
		if n != 1 {
			t.Errorf("day %s kept %d", day, n)
		}
	}
	if len(daily) < 334 || len(daily) > 336 {
		t.Errorf("daily tier spans %d days", len(daily))
	}
	for month, n := range monthly {
		if n != 1 {
			t.Errorf("month %s kept %d", month, n)
		}
	}
	if len(monthly) != 6 {
		t.Errorf("monthly tier spans %d months: %v", len(monthly), monthly)
	}
}

func TestDecideDropsBeyondLastTierButKeepsNewest(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	p, _ := Parse("7d:all")
	times := []time.Time{now.AddDate(0, 0, -20), now.AddDate(0, 0, -21)}
	ds := p.Decide(times, now, time.UTC)
	if !ds[0].Keep || ds[0].Reason != "newest" {
		t.Errorf("newest: %+v", ds[0])
	}
	if ds[1].Keep || ds[1].Reason != "older than 7d" {
		t.Errorf("older: %+v", ds[1])
	}
}

func TestDecideBucketsInLocalTime(t *testing.T) {
	loc := warsaw(t)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, loc)
	p, _ := Parse("forever:daily")
	// 22:30 UTC on 1 June is 00:30 on 2 June in Warsaw: a day of its own.
	times := []time.Time{
		time.Date(2026, 6, 2, 1, 0, 0, 0, loc),
		time.Date(2026, 6, 1, 22, 30, 0, 0, time.UTC),
		time.Date(2026, 6, 1, 21, 30, 0, 0, time.UTC),
		time.Date(2026, 6, 1, 20, 0, 0, 0, time.UTC),
	}
	got := kept(times, p.Decide(times, now, loc))
	if len(got) != 2 || !got[0].Equal(times[0]) || !got[1].Equal(times[2]) {
		t.Errorf("kept %v", got)
	}
}

func TestDecideAcrossDSTChange(t *testing.T) {
	loc := warsaw(t)
	// 25 October 2026 has 25 hours in Warsaw.
	start := time.Date(2026, 10, 26, 0, 0, 0, 0, loc)
	var times []time.Time
	for at := start.Add(-30 * time.Minute); !at.Before(time.Date(2026, 10, 24, 0, 0, 0, 0, loc)); at = at.Add(-30 * time.Minute) {
		times = append(times, at)
	}
	p, _ := Parse("forever:daily")
	got := kept(times, p.Decide(times, start.AddDate(0, 1, 0), loc))
	if len(got) != 2 || got[0].Format("2006-01-02 15:04") != "2026-10-25 23:30" || got[1].Format("2006-01-02 15:04") != "2026-10-24 23:30" {
		t.Errorf("kept %v", got)
	}
}

func TestDecideWeeklyUsesISOWeeks(t *testing.T) {
	now := time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC)
	p, _ := Parse("forever:weekly")
	// 2026-12-31 (Thu) and 2027-01-03 (Sun) are both ISO week 2026-W53.
	times := []time.Time{
		time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC),
		time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC),
	}
	ds := p.Decide(times, now, time.UTC)
	want := []bool{true, true, false, true}
	for i := range want {
		if ds[i].Keep != want[i] {
			t.Errorf("%s keep = %v (%s)", times[i].Format("2006-01-02"), ds[i].Keep, ds[i].Reason)
		}
	}
	if ds[2].Reason != "forever:weekly 2026-W53, a newer one kept" {
		t.Errorf("reason %q", ds[2].Reason)
	}
}

func TestMonthCutoffClampsToShorterMonths(t *testing.T) {
	cases := map[string]string{
		"2027-03-31": "2027-02-28",
		"2027-03-30": "2027-02-28",
		"2027-03-29": "2027-02-28",
		"2027-03-28": "2027-02-28",
		"2027-03-27": "2027-02-27",
		"2027-04-01": "2027-03-01",
		"2027-01-31": "2026-12-31",
	}
	for now, want := range cases {
		n, _ := time.Parse("2006-01-02", now)
		if got := (Age{N: 1, Unit: 'm'}).Cutoff(n).Format("2006-01-02"); got != want {
			t.Errorf("1m before %s = %s, want %s", now, got, want)
		}
	}
	leap, _ := time.Parse("2006-01-02", "2028-02-29")
	if got := (Age{N: 1, Unit: 'y'}).Cutoff(leap).Format("2006-01-02"); got != "2027-02-28" {
		t.Errorf("1y before 2028-02-29 = %s", got)
	}
}

func TestParseRejectsOverflowingAges(t *testing.T) {
	for _, in := range []string{"9000000h:all", "1001y:all", "1000y:all,30000w:daily", "99999999999999999999d:all"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) accepted", in)
		}
	}
	if _, err := Parse("1000y:monthly"); err != nil {
		t.Error(err)
	}
	now := time.Now()
	p, err := Parse("2600000h:all,400y:daily")
	if err != nil {
		t.Fatal(err)
	}
	if c := p[0].Age.Cutoff(now); !c.Before(now.AddDate(-290, 0, 0)) {
		t.Errorf("2600000h cutoff %s", c)
	}
}

func TestHourlyKeepsBothRepeatedHoursAtFallBack(t *testing.T) {
	loc := warsaw(t)
	// 02:00-02:59 happens twice on 25 October 2026 in Warsaw.
	first := time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)  // 02:30 CEST
	second := time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC) // 02:30 CET
	p, _ := Parse("forever:hourly")
	ds := p.Decide([]time.Time{second, first}, second.Add(time.Hour), loc)
	if !ds[0].Keep || !ds[1].Keep {
		t.Errorf("%+v", ds)
	}
}
