package prayer

import (
	"bufio"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNextFajrStrictlyAfter(t *testing.T) {
	c, err := Cairo()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 21, 4, 8, 11, 0, c.Loc)
	f := c.NextFajr(now)
	if !f.After(now) {
		t.Fatalf("next fajr %v not after %v", f, now)
	}
}

func TestFajrEightDates(t *testing.T) {
	// Reference values computed with NOAA solar position equations
	// (US NOAA Global Monitoring Laboratory solar calculator algorithm),
	// Egyptian General Authority of Survey parameters: Fajr angle 19.5°,
	// Cairo 30.0444N 31.2357E, Africa/Cairo. Tolerance 2 minutes.
	c, err := Cairo()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		now  string
		want string
	}{
		{"2026-01-15T00:00:00+02:00", "2026-01-15 05:20:33 EET"},  // winter
		{"2026-03-20T00:00:00+02:00", "2026-03-20 04:32:30 EET"},  // spring equinox
		{"2026-04-25T00:00:00+03:00", "2026-04-25 04:44:51 EEST"}, // DST summer
		{"2026-06-21T00:00:00+03:00", "2026-06-21 04:08:11 EEST"}, // summer solstice
		{"2026-09-23T00:00:00+03:00", "2026-09-23 05:16:53 EEST"}, // autumn equinox
		{"2026-10-30T00:00:00+02:00", "2026-10-30 04:39:24 EET"},  // after DST end
		{"2026-12-21T00:00:00+02:00", "2026-12-21 05:13:49 EET"},  // winter solstice
		{"2027-01-10T00:00:00+02:00", "2027-01-10 05:20:19 EET"},  // winter
	}
	for _, tt := range tests {
		now, err := time.Parse(time.RFC3339, tt.now)
		if err != nil {
			t.Fatal(err)
		}
		want, err := time.ParseInLocation("2006-01-02 15:04:05 MST", tt.want, c.Loc)
		if err != nil {
			t.Fatalf("parse want %q: %v", tt.want, err)
		}
		got := c.NextFajr(now)
		diff := got.Sub(want)
		if diff < 0 {
			diff = -diff
		}
		if diff > 2*time.Minute {
			t.Fatalf("date %s: got %v want %v diff %v", tt.now, got, want, diff)
		}
	}
}

func TestFajrCSV(t *testing.T) {
	path := filepath.Join("testdata", "cairo_fajr.csv")
	f, err := os.Open(path)
	if err != nil {
		t.Skip("no cairo_fajr.csv")
	}
	defer f.Close()
	c, err := Cairo()
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		// format: YYYY-MM-DD,HH:MM
		var dateStr, hm string
		if _, err := fmtSscanf2(line, &dateStr, &hm); err != nil {
			continue
		}
		day, err := time.ParseInLocation("2006-01-02", dateStr, c.Loc)
		if err != nil {
			continue
		}
		want, err := time.ParseInLocation("2006-01-02 15:04", dateStr+" "+hm, c.Loc)
		if err != nil {
			continue
		}
		got := c.NextFajr(day)
		diff := got.Sub(want)
		if diff < 0 {
			diff = -diff
		}
		if diff > 2*time.Minute {
			t.Fatalf("%s: got %v want %v", dateStr, got, want)
		}
	}
}

func fmtSscanf2(line string, a, b *string) (int, error) {
	// simple CSV split
	for i := 0; i < len(line); i++ {
		if line[i] == ',' {
			*a = line[:i]
			*b = line[i+1:]
			return 2, nil
		}
	}
	return 0, os.ErrInvalid
}
