package rates

import (
	"testing"
	"time"
)

var hourly = Plan{Period: PeriodHour, Tolerance: 10, Tiers: []Tier{
	{Min: 1, Max: 1, Price: 1.00},
	{Min: 2, Max: 3, Price: 0.75},
	{Min: 4, Max: 999, Price: 0.50},
}}

func TestElapsedMinutesRoundsEveryFractionUp(t *testing.T) {
	entry := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	cases := map[time.Duration]int{
		0:                              1, // the first minute starts at entry
		time.Second:                    1,
		time.Minute:                    1,
		time.Minute + time.Second:      2,
		9*time.Minute + 30*time.Second: 10,
		10 * time.Minute:               10,
		10*time.Minute + time.Second:   11,
		25*time.Hour + 59*time.Second:  1501,
		-time.Minute:                   1, // device clock skew never yields a negative stay
	}
	for stay, want := range cases {
		if got := ElapsedMinutes(entry, entry.Add(stay)); got != want {
			t.Errorf("ElapsedMinutes(%v) = %d, want %d", stay, got, want)
		}
	}
}

// The user's example: tolerance 10 → free up to minute 10, then the whole stay is charged.
func TestToleranceIsFreeUntilItsLastMinuteThenTheWholeStayCounts(t *testing.T) {
	entry := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	cases := []struct {
		stay time.Duration
		want float64
	}{
		{9*time.Minute + 30*time.Second, 0},
		{10 * time.Minute, 0},
		{10*time.Minute + time.Second, 1.00}, // minute 11 started: 11 minutes = 1 hour
		{59 * time.Minute, 1.00},
	}
	for _, c := range cases {
		if got := hourly.Amount(ElapsedMinutes(entry, entry.Add(c.stay))); got != c.want {
			t.Errorf("stay %v: got %.2f, want %.2f", c.stay, got, c.want)
		}
	}
}

func TestHourlyTiersAreCumulative(t *testing.T) {
	cases := map[int]float64{
		60:  1.00, // 1 hour
		61:  1.75, // 2 hours: 1.00 + 0.75
		180: 2.50, // 3 hours: 1.00 + 0.75*2
		300: 3.50, // 5 hours: 1.00 + 1.50 + 0.50*2
	}
	for minutes, want := range cases {
		if got := hourly.Amount(minutes); got != want {
			t.Errorf("%d minutes: got %.2f, want %.2f", minutes, got, want)
		}
	}
}

func TestUnitsPastTheLastTierUseTheLastPrice(t *testing.T) {
	plan := Plan{Period: PeriodHour, Tiers: []Tier{{Min: 1, Max: 1, Price: 2}, {Min: 2, Max: 2, Price: 1}}}
	if got := plan.Amount(4 * 60); got != 5 { // 2 + 1 + 1 + 1
		t.Fatalf("got %.2f, want 5.00", got)
	}
}

func TestDailyPeriodCountsDaysOrFraction(t *testing.T) {
	plan := Plan{Period: PeriodDay, Tolerance: 0, Tiers: []Tier{{Min: 1, Max: 1, Price: 10}, {Min: 2, Max: 30, Price: 8}}}
	cases := map[int]float64{
		1:    10, // a minute is a fraction of the first day
		1440: 10,
		1441: 18, // the second day started
		4320: 26, // 3 days
	}
	for minutes, want := range cases {
		if got := plan.Amount(minutes); got != want {
			t.Errorf("%d minutes: got %.2f, want %.2f", minutes, got, want)
		}
	}
}

func TestUnknownPeriodIsChargedByHour(t *testing.T) {
	// parktarifas.periodo defaults to '0'; the web always charged those rates by hour.
	plan := Plan{Period: "0", Tiers: []Tier{{Min: 1, Max: 999, Price: 1}}}
	if got := plan.Amount(61); got != 2 {
		t.Fatalf("got %.2f, want 2.00", got)
	}
}

func TestPlanWithoutTiersOwesNothing(t *testing.T) {
	if got := (Plan{Period: PeriodHour}).Amount(500); got != 0 {
		t.Fatalf("got %.2f, want 0", got)
	}
}

func TestAmountIsRoundedToCents(t *testing.T) {
	plan := Plan{Period: PeriodHour, Tiers: []Tier{{Min: 1, Max: 999, Price: 0.1}}}
	if got := plan.Amount(3 * 60); got != 0.3 { // 0.1*3 is 0.30000000000000004 in float64
		t.Fatalf("got %v, want 0.3", got)
	}
}

// Probes from the independent verification: real stays through ElapsedMinutes and Amount.
func TestStaysAreChargedFromEntryToExitSeconds(t *testing.T) {
	entry := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	hourly := Plan{Period: PeriodHour, Tolerance: 10, Tiers: []Tier{{Min: 1, Max: 2, Price: 1.5}, {Min: 3, Max: 4, Price: 1}}}
	daily := Plan{Period: PeriodDay, Tiers: []Tier{{Min: 1, Max: 1, Price: 10}}}
	cases := []struct {
		plan Plan
		stay time.Duration
		want float64
	}{
		{hourly, 9*time.Minute + 30*time.Second, 0},
		{hourly, 10 * time.Minute, 0},
		{hourly, 10*time.Minute + time.Second, 1.5},
		{hourly, 61 * time.Minute, 3},
		{hourly, 3*time.Hour + time.Second, 5},
		{hourly, 5 * time.Hour, 6},
		{daily, 24 * time.Hour, 10},
		{daily, 24*time.Hour + time.Minute, 20},
	}
	for _, c := range cases {
		if got := c.plan.Amount(ElapsedMinutes(entry, entry.Add(c.stay))); got != c.want {
			t.Errorf("%s plan, stay %v: got %.2f, want %.2f", c.plan.Period, c.stay, got, c.want)
		}
	}
}
