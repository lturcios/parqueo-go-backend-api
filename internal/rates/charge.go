// Package rates holds the parking rate rules shared by the owed-amount projection and
// the web rate management.
package rates

import (
	"math"
	"time"
)

// Periods stored in parktarifas.periodo.
const (
	PeriodHour = "H"
	PeriodDay  = "D"
)

// Tier charges Price per unit for units Min through Max (both inclusive, 1-based).
type Tier struct {
	Min   int
	Max   int
	Price float64
}

// Plan is a rate code: its unit, tolerance and cumulative tiers sorted by Min.
type Plan struct {
	Period    string
	Tolerance int // minutes
	Tiers     []Tier
}

// ElapsedMinutes returns the stay in whole minutes, rounding any fraction up. The first
// minute starts at entry, so every stay counts at least one minute.
func ElapsedMinutes(entry, exit time.Time) int {
	minutes := int(math.Ceil(exit.Sub(entry).Seconds() / 60))
	if minutes < 1 {
		return 1
	}
	return minutes
}

// unitMinutes returns the length of a charging unit. Anything but 'D' is charged by hour,
// as the web always did (parktarifas.periodo defaults to '0').
func (p Plan) unitMinutes() int {
	if p.Period == PeriodDay {
		return 24 * 60
	}
	return 60
}

// Amount returns what a stay of the given minutes costs. A stay within the tolerance is
// free; past it, the whole stay is charged in units (hours or days) or fraction, through
// the cumulative tiers, and units past the last tier use the last tier's price.
func (p Plan) Amount(minutes int) float64 {
	if len(p.Tiers) == 0 || minutes <= p.Tolerance {
		return 0
	}
	unit := p.unitMinutes()
	remaining := (minutes + unit - 1) / unit
	var total float64
	for _, tier := range p.Tiers {
		if remaining <= 0 {
			break
		}
		size := tier.Max - tier.Min + 1
		if size < 1 {
			continue // a malformed stored tier covers no units
		}
		units := min(size, remaining)
		total += float64(units) * tier.Price
		remaining -= units
	}
	if remaining > 0 {
		total += float64(remaining) * p.Tiers[len(p.Tiers)-1].Price
	}
	return math.Round(total*100) / 100
}
