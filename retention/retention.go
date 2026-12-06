// Package retention implements tiered retention policies: age thresholds,
// each with the granularity of backups kept up to that age.
//
//	30d:all,1y:daily,5y:monthly,forever:yearly
//
// keeps every backup for 30 days, then the newest of each day up to a year,
// the newest of each month up to five years and the newest of each year
// forever. Without a trailing "forever" tier, backups older than the last
// threshold are deleted. Periods (days, weeks, months, years) are calendar
// periods in the given location, normally the TZ of the process.
package retention

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Grain is how many backups a tier keeps.
type Grain int

const (
	All Grain = iota
	Hourly
	Daily
	Weekly
	Monthly
	Yearly
)

var grainNames = []string{"all", "hourly", "daily", "weekly", "monthly", "yearly"}

func (g Grain) String() string { return grainNames[g] }

// bucket names the period t falls into.
func (g Grain) bucket(t time.Time) string {
	switch g {
	case Hourly:
		return t.Format("2006-01-02T15h")
	case Daily:
		return t.Format("2006-01-02")
	case Weekly:
		y, w := t.ISOWeek()
		return fmt.Sprintf("%d-W%02d", y, w)
	case Monthly:
		return t.Format("2006-01")
	case Yearly:
		return t.Format("2006")
	}
	return ""
}

// Age is a calendar age threshold; N == 0 means forever.
type Age struct {
	N    int
	Unit byte // h, d, w, m (months), y
}

// Forever reports whether a has no limit.
func (a Age) Forever() bool { return a.N == 0 }

func (a Age) String() string {
	if a.Forever() {
		return "forever"
	}
	return strconv.Itoa(a.N) + string(a.Unit)
}

// Cutoff returns the oldest time still within a, counted back from now.
func (a Age) Cutoff(now time.Time) time.Time {
	switch a.Unit {
	case 'h':
		return now.Add(-time.Duration(a.N) * time.Hour)
	case 'd':
		return now.AddDate(0, 0, -a.N)
	case 'w':
		return now.AddDate(0, 0, -7*a.N)
	case 'm':
		return now.AddDate(0, -a.N, 0)
	case 'y':
		return now.AddDate(-a.N, 0, 0)
	}
	return time.Time{}
}

// approx orders thresholds whose calendar lengths differ (1m vs 30d).
func (a Age) approx() time.Duration {
	day := 24 * time.Hour
	unit := map[byte]time.Duration{'h': time.Hour, 'd': day, 'w': 7 * day, 'm': 30 * day, 'y': 365 * day}[a.Unit]
	return time.Duration(a.N) * unit
}

// Tier keeps backups up to Age with granularity Keep.
type Tier struct {
	Age  Age
	Keep Grain
}

func (t Tier) String() string { return t.Age.String() + ":" + t.Keep.String() }

// Policy is a list of tiers ordered by increasing age.
type Policy []Tier

func (p Policy) String() string {
	parts := make([]string, len(p))
	for i, t := range p {
		parts[i] = t.String()
	}
	return strings.Join(parts, ",")
}

// Parse reads "AGE:GRAIN[,AGE:GRAIN...]". AGE is N followed by h, d, w, m
// (calendar months) or y, or "forever" for the last tier; GRAIN is all,
// hourly, daily, weekly, monthly or yearly. An empty string is no policy.
func Parse(s string) (Policy, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	var p Policy
	for _, part := range strings.Split(s, ",") {
		t, err := parseTier(strings.ToLower(strings.TrimSpace(part)))
		if err != nil {
			return nil, err
		}
		if n := len(p); n > 0 {
			prev := p[n-1]
			switch {
			case prev.Age.Forever():
				return nil, fmt.Errorf("tier %q follows %q; forever must be the last tier", t, prev)
			case !t.Age.Forever() && t.Age.approx() <= prev.Age.approx():
				return nil, fmt.Errorf("tier %q must be older than %q", t, prev)
			case t.Keep < prev.Keep:
				return nil, fmt.Errorf("tier %q keeps more than the younger %q", t, prev)
			}
		}
		p = append(p, t)
	}
	return p, nil
}

func parseTier(s string) (Tier, error) {
	age, grain, ok := strings.Cut(s, ":")
	if !ok {
		return Tier{}, fmt.Errorf("retention tier %q: want AGE:GRAIN, e.g. 30d:all", s)
	}
	t := Tier{Keep: -1}
	for i, n := range grainNames {
		if strings.TrimSpace(grain) == n {
			t.Keep = Grain(i)
		}
	}
	if t.Keep < 0 {
		return Tier{}, fmt.Errorf("retention tier %q: grain must be one of %s", s, strings.Join(grainNames, ", "))
	}
	age = strings.TrimSpace(age)
	if age == "forever" {
		return t, nil
	}
	if len(age) < 2 || !strings.Contains("hdwmy", age[len(age)-1:]) {
		return Tier{}, fmt.Errorf("retention tier %q: age must be N followed by h, d, w, m or y, or forever", s)
	}
	n, err := strconv.Atoi(age[:len(age)-1])
	if err != nil || n <= 0 {
		return Tier{}, fmt.Errorf("retention tier %q: age must be a positive number", s)
	}
	t.Age = Age{N: n, Unit: age[len(age)-1]}
	return t, nil
}

// Decision is the verdict on one backup.
type Decision struct {
	Keep   bool
	Reason string
}

// Decide judges backups taken at times (sorted newest first). The newest is
// always kept; within a tier the newest backup of each period stays.
func (p Policy) Decide(times []time.Time, now time.Time, loc *time.Location) []Decision {
	if loc == nil {
		loc = time.Local
	}
	now = now.In(loc)
	cutoffs := make([]time.Time, len(p))
	for i, t := range p {
		if !t.Age.Forever() {
			cutoffs[i] = t.Age.Cutoff(now)
		}
	}
	seen := map[string]bool{}
	out := make([]Decision, len(times))
	for i, at := range times {
		at = at.In(loc)
		tier := -1
		for j, t := range p {
			if t.Age.Forever() || !at.Before(cutoffs[j]) {
				tier = j
				break
			}
		}
		if tier < 0 {
			out[i] = Decision{Reason: "older than " + p[len(p)-1].Age.String()}
			if i == 0 {
				out[i] = Decision{Keep: true, Reason: "newest"}
			}
			continue
		}
		t := p[tier]
		if t.Keep == All {
			out[i] = Decision{Keep: true, Reason: t.String()}
			continue
		}
		key := t.Keep.bucket(at)
		label := t.String() + " " + key
		if id := strconv.Itoa(tier) + "|" + key; !seen[id] {
			seen[id] = true
			out[i] = Decision{Keep: true, Reason: label}
		} else {
			out[i] = Decision{Reason: label + ", a newer one kept"}
		}
	}
	return out
}
