package membership

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func day(s string) time.Time {
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return d
}

func TestNextStartChainsTheDayAfterTheLatestEndWhileValid(t *testing.T) {
	cases := []struct {
		name      string
		latestEnd *time.Time
		today     string
		want      string
	}{
		{"no period yet", nil, "2026-12-05", "2026-12-05"},
		{"ends in the future", ptr(day("2026-12-20")), "2026-12-05", "2026-12-21"},
		{"ends today (still valid until 23:59:59)", ptr(day("2026-12-05")), "2026-12-05", "2026-12-06"},
		{"ended yesterday starts today", ptr(day("2026-12-04")), "2026-12-05", "2026-12-05"},
		{"ended long ago starts today", ptr(day("2026-01-31")), "2026-12-05", "2026-12-05"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := NextStart(c.latestEnd, day(c.today)); !got.Equal(day(c.want)) {
				t.Fatalf("expected %s, got %s", c.want, got.Format("2006-01-02"))
			}
		})
	}
}

func ptr(t time.Time) *time.Time { return &t }

func TestCourtesyPeriodEndsDaysMinusOneAfterItsStart(t *testing.T) {
	start, end := CourtesyPeriod(ptr(day("2026-12-20")), day("2026-12-05"), 15)
	if !start.Equal(day("2026-12-21")) || !end.Equal(day("2027-01-04")) {
		t.Fatalf("unexpected courtesy %s..%s", start.Format("2006-01-02"), end.Format("2006-01-02"))
	}
	start, end = CourtesyPeriod(ptr(day("2026-12-01")), day("2026-12-05"), 1)
	if !start.Equal(day("2026-12-05")) || !end.Equal(day("2026-12-05")) {
		t.Fatalf("one courtesy day of an expired membership must be today, got %s..%s", start.Format("2006-01-02"), end.Format("2006-01-02"))
	}
}

func TestNormalizePlateKeepsUppercaseLettersAndDigits(t *testing.T) {
	for raw, want := range map[string]string{"p-123 abc": "P123ABC", " ab 12 ": "AB12", "ñ1·2 3": "Ñ123"} {
		got, ok := NormalizePlate(raw)
		if !ok || got != want {
			t.Errorf("%q: expected %q, got %q (%v)", raw, want, got, ok)
		}
	}
	for _, raw := range []string{"", "--", "AB", "ABCDEFGHIJK"} {
		if got, ok := NormalizePlate(raw); ok {
			t.Errorf("%q must be rejected, got %q", raw, got)
		}
	}
	if CleanPlate("ab-1") != "AB1" {
		t.Errorf("CleanPlate must not enforce a length")
	}
}

func TestStateOfALatestEnd(t *testing.T) {
	today := day("2026-12-05")
	cases := []struct {
		end      string
		state    string
		daysLeft int
	}{
		{"2026-12-04", StateExpired, 0},
		{"2026-12-05", StateExpiring, 0},
		{"2026-12-12", StateExpiring, 7},
		{"2026-12-13", StateValid, 8},
		{"2027-01-04", StateValid, 30},
	}
	for _, c := range cases {
		state, left := StateOf(day(c.end), today)
		if state != c.state || left != c.daysLeft {
			t.Errorf("end %s: expected %s/%d, got %s/%d", c.end, c.state, c.daysLeft, state, left)
		}
	}
}

func validPlan() Plan {
	return Plan{Code: 9001, Description: "  Monthly ", Duration: 1, Unit: "m", Price: 25, Active: true}
}

func TestPlanNormalizeTrimsAndUppercasesTheUnit(t *testing.T) {
	p, err := validPlan().Normalize()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if p.Description != "Monthly" || p.Unit != "M" || p.Price != 25 {
		t.Fatalf("unexpected plan %+v", p)
	}
}

func TestPlanNormalizeRejectsInvalidPlans(t *testing.T) {
	cases := map[string]func(*Plan){
		"zero code":            func(p *Plan) { p.Code = 0 },
		"huge code":            func(p *Plan) { p.Code = 1 << 40 },
		"missing description":  func(p *Plan) { p.Description = "  " },
		"long description":     func(p *Plan) { p.Description = strings.Repeat("d", 51) },
		"zero duration":        func(p *Plan) { p.Duration = 0 },
		"duration over a year": func(p *Plan) { p.Duration = 367 },
		"unknown unit":         func(p *Plan) { p.Unit = "W" },
		"negative price":       func(p *Plan) { p.Price = -1 },
		"three decimals":       func(p *Plan) { p.Price = 10.125 },
		"huge price":           func(p *Plan) { p.Price = 1e9 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := validPlan()
			mutate(&p)
			_, err := p.Normalize()
			var verr ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("expected a validation error, got %v", err)
			}
		})
	}
	p := validPlan()
	p.Price = 0
	p.Duration = 366
	p.Unit = "D"
	if _, err := p.Normalize(); err != nil {
		t.Fatalf("a free 366-day plan is valid, got %v", err)
	}
}

func TestPlateChangeObservationsFillsThePreviousPlate(t *testing.T) {
	got := ObservationsTemplate("P123ABC")
	if got != "Cambio de placa solicitado por el cliente: P123ABC → {nueva}" {
		t.Fatalf("unexpected template %q", got)
	}
	if ObservationsFor("P123ABC", "XYZ987") != "Cambio de placa solicitado por el cliente: P123ABC → XYZ987" {
		t.Fatalf("unexpected observations %q", ObservationsFor("P123ABC", "XYZ987"))
	}
}
