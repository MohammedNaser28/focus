package prayer

import (
	"bufio"
	"math"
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

func prayTimesFajr(day time.Time, lat, lon, angle float64, loc *time.Location) time.Time {
	// PrayTimes-style calculation (independent reference).
	// Based on PrayTimes.org standard method: http://praytimes.org/calculation
	y, m, d := day.In(loc).Date()
	_ = m
	// Julian date
	jd := float64(int(365.25*float64(y+4716))) + float64(int(30.6001*float64(int(monthNum(m))+1))) + float64(d) - 1524.5
	if monthNum(m) > 2 {
		// adjust
	}
	// simpler: use civil JD
	jd = julianDay2(y, int(m), d)
	D := jd - 2451545.0
	g := deg2rad(fmod(357.529+0.98560028*D, 360))
	q := fmod(280.459+0.98564736*D, 360)
	L := fmod(q+1.915*sin(g)+0.020*sin(2*g), 360)
	e := deg2rad(23.439 - 0.00000036*D)
	RA := rad2deg(atan2(cos(e)*sin(deg2rad(L)), cos(deg2rad(L)))) / 15.0
	EqT := q/15.0 - fixHour(RA)
	// timezone offset hours
	_, off := time.Date(y, m, d, 12, 0, 0, 0, loc).Zone()
	tz := float64(off) / 3600.0
	Dhuhr := 12.0 + tz - lon/15.0 - EqT
	fajr := Dhuhr - tAngle(lat, solarDec(D), angle)
	hh := int(fajr)
	mm := int((fajr - float64(hh)) * 60)
	ss := int(((fajr-float64(hh))*60 - float64(mm)) * 60)
	return time.Date(y, m, d, hh, mm, ss, 0, loc)
}

func monthNum(m time.Month) int { return int(m) }
func julianDay2(year, month, day int) float64 {
	if month <= 2 {
		year--
		month += 12
	}
	A := mathFloor(float64(year) / 100)
	B := 2 - A + mathFloor(A/4)
	return mathFloor(365.25*float64(year+4716)) + mathFloor(30.6001*float64(month+1)) + float64(day) + B - 1524.5
}
func deg2rad(d float64) float64  { return d * 3.141592653589793 / 180.0 }
func rad2deg(r float64) float64  { return r * 180.0 / 3.141592653589793 }
func sin(x float64) float64      { return mathSin(x) }
func cos(x float64) float64      { return mathCos(x) }
func atan2(y, x float64) float64 { return mathAtan2(y, x) }
func mathFloor(x float64) float64 {
	return float64(int(x) - func() int {
		if x < 0 && x != float64(int(x)) {
			return 1
		}
		return 0
	}())
}
func mathSin(x float64) float64      { return math.Sin(x) }
func mathCos(x float64) float64      { return math.Cos(x) }
func mathAtan2(y, x float64) float64 { return math.Atan2(y, x) }
func fmod(a, b float64) float64 {
	r := math.Mod(a, b)
	if r < 0 {
		r += b
	}
	return r
}
func fixHour(a float64) float64 {
	a = fmod(a, 24)
	if a < 0 {
		a += 24
	}
	return a
}
func solarDec(D float64) float64 {
	g := deg2rad(fmod(357.529+0.98560028*D, 360))
	q := fmod(280.459+0.98564736*D, 360)
	L := fmod(q+1.915*sin(g)+0.020*sin(2*g), 360)
	e := deg2rad(23.439 - 0.00000036*D)
	return rad2deg(math.Asin(math.Sin(e) * math.Sin(deg2rad(L))))
}
func tAngle(lat, dec, angle float64) float64 {
	latR := deg2rad(lat)
	decR := deg2rad(dec)
	term := (-math.Sin(deg2rad(angle)) - math.Sin(latR)*math.Sin(decR)) / (math.Cos(latR) * math.Cos(decR))
	if term > 1 {
		term = 1
	}
	if term < -1 {
		term = -1
	}
	return rad2deg(math.Acos(term)) / 15.0
}

func TestFajrAgainstPrayTimes(t *testing.T) {
	c, err := Cairo()
	if err != nil {
		t.Fatal(err)
	}
	maxDiff := time.Duration(0)
	var maxDay time.Time
	var maxA, maxB time.Time
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, c.Loc)
	for i := 0; i < 365; i++ {
		day := start.AddDate(0, 0, i)
		now := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, c.Loc)
		a := c.NextFajr(now)
		b := prayTimesFajr(now, CairoLat, CairoLon, FajrAngle, c.Loc)
		// normalize b to same day
		by, bm, bd := a.Date()
		b = time.Date(by, bm, bd, b.Hour(), b.Minute(), b.Second(), 0, c.Loc)
		diff := a.Sub(b)
		if diff < 0 {
			diff = -diff
		}
		if diff > maxDiff {
			maxDiff = diff
			maxDay = now
			maxA = a
			maxB = b
		}
	}
	t.Logf("max disagreement NOAA vs PrayTimes: %v on %s (NOAA=%s PrayTimes=%s)", maxDiff, maxDay.Format("2006-01-02"), maxA.Format("15:04:05"), maxB.Format("15:04:05"))
	if maxDiff > 10*time.Minute {
		t.Fatalf("disagreement too large: %v", maxDiff)
	}
}
