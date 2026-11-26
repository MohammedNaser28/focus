package prayer

import (
	"math"
	"time"
)

const (
	// Egyptian General Authority of Survey
	FajrAngle = 19.5
	CairoLat  = 30.0444
	CairoLon  = 31.2357
)

type Calculator struct {
	Lat   float64
	Lon   float64
	Loc   *time.Location
	Angle float64
}

func Cairo() (*Calculator, error) {
	loc, err := time.LoadLocation("Africa/Cairo")
	if err != nil {
		return nil, err
	}
	return &Calculator{Lat: CairoLat, Lon: CairoLon, Loc: loc, Angle: FajrAngle}, nil
}

func (c *Calculator) NextFajr(now time.Time) time.Time {
	now = now.In(c.Loc)
	// search day by day starting from today
	for i := 0; i < 3; i++ {
		d := dateOnly(now.AddDate(0, 0, i), c.Loc)
		t := c.fajrOn(d)
		if t.After(now) {
			return t
		}
	}
	// fallback: next day 04:30
	d := dateOnly(now.AddDate(0, 0, 1), c.Loc)
	return time.Date(d.Year(), d.Month(), d.Day(), 4, 30, 0, 0, c.Loc)
}

func dateOnly(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

func (c *Calculator) fajrOn(day time.Time) time.Time {
	// NOAA solar calculations, simplified for sunrise/fajr angle.
	// Julian day
	jd := julianDay(day.Year(), int(day.Month()), day.Day())
	jc := (jd - 2451545.0) / 36525.0
	// solar declination and equation of time
	decl := solarDeclination(jc)
	eqTime := equationOfTime(jc)
	// hour angle for fajr: sun at -angle below horizon
	ha := hourAngle(c.Lat, decl, -c.Angle)
	// solar noon in minutes from midnight UTC
	solarNoon := 720.0 - 4.0*c.Lon - eqTime
	fajrUTCMin := solarNoon - 4.0*ha
	// convert to local time on that day
	utcMidnight := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	fajrUTC := utcMidnight.Add(time.Duration(fajrUTCMin * float64(time.Minute)))
	local := fajrUTC.In(c.Loc)
	// ensure same calendar day in local? fajr is early morning - should be same day
	// but keep the computed time; adjust to that local date
	ly, lm, ld := day.In(c.Loc).Date()
	return time.Date(ly, lm, ld, local.Hour(), local.Minute(), local.Second(), local.Nanosecond(), c.Loc)
}

func julianDay(year, month, day int) float64 {
	if month <= 2 {
		year--
		month += 12
	}
	a := math.Floor(float64(year) / 100.0)
	b := 2 - a + math.Floor(a/4.0)
	return math.Floor(365.25*float64(year+4716)) + math.Floor(30.6001*float64(month+1)) + float64(day) + b - 1524.5
}

func solarDeclination(jc float64) float64 {
	l0 := mod(280.46646+jc*(36000.76983+0.0003032*jc), 360)
	m := 357.52911 + jc*(35999.05029-0.0001537*jc)
	sunEq := math.Sin(rad(m))*(1.914602-jc*(0.004817+0.000014*jc)) + math.Sin(rad(2*m))*(0.019993-0.000101*jc) + math.Sin(rad(3*m))*0.000289
	sunTrueLong := l0 + sunEq
	omega := 125.04 - 1934.136*jc
	lambda := sunTrueLong - 0.00569 - 0.00478*math.Sin(rad(omega))
	epsilon := meanObliqEcliptic(jc) + 0.00256*math.Cos(rad(omega))
	return deg(math.Asin(math.Sin(rad(epsilon)) * math.Sin(rad(lambda))))
}

func equationOfTime(jc float64) float64 {
	l0 := mod(280.46646+jc*(36000.76983+0.0003032*jc), 360)
	m := 357.52911 + jc*(35999.05029-0.0001537*jc)
	e := 0.016708634 - jc*(0.000042037+0.0000001267*jc)
	epsilon := meanObliqEcliptic(jc)
	y := math.Tan(rad(epsilon/2)) * math.Tan(rad(epsilon/2))
	sin2l0 := math.Sin(2 * rad(l0))
	sinm := math.Sin(rad(m))
	cos2l0 := math.Cos(2 * rad(l0))
	sin4l0 := math.Sin(4 * rad(l0))
	sin2m := math.Sin(2 * rad(m))
	return 4 * deg(y*sin2l0-2*e*sinm+4*e*y*sinm*cos2l0-0.5*y*y*sin4l0-1.25*e*e*sin2m)
}

func meanObliqEcliptic(jc float64) float64 {
	seconds := 21.448 - jc*(46.815+jc*(0.00059-jc*0.001813))
	return 23.0 + (26.0+(seconds/60.0))/60.0
}

func hourAngle(lat, decl, altitude float64) float64 {
	latR := rad(lat)
	declR := rad(decl)
	altR := rad(altitude)
	cosH := (math.Sin(altR) - math.Sin(latR)*math.Sin(declR)) / (math.Cos(latR) * math.Cos(declR))
	if cosH > 1 {
		cosH = 1
	}
	if cosH < -1 {
		cosH = -1
	}
	return deg(math.Acos(cosH))
}

func rad(d float64) float64 { return d * math.Pi / 180.0 }
func deg(r float64) float64 { return r * 180.0 / math.Pi }
func mod(a, b float64) float64 {
	m := math.Mod(a, b)
	if m < 0 {
		m += b
	}
	return m
}
