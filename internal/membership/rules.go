// Package membership holds the rules of the monthly membership web management: plans,
// the list of memberships, courtesy extensions and plate changes. The tables are shared
// with the Java API, which sells paid periods; the period chaining here follows its rules.
package membership

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Units of a plan duration and types of a period, as stored.
const (
	UnitMonths = "M"
	UnitDays   = "D"

	TypeSale      = "compra"
	TypeExtension = "extension"
	TypeCourtesy  = "cortesia"
)

// States of a membership, derived from its latest end date.
const (
	StateValid    = "vigente"
	StateExpiring = "por_vencer"
	StateExpired  = "vencida"
	// FilterAll lists every membership regardless of its state.
	FilterAll = "todas"
)

// Business bounds. The column sizes come from migrations/002_memberships.sql.
const (
	ExpiringDays          = 7  // "por vencer": the latest end is within the next 7 days
	MaxCourtesyDays       = 31 // assumption, to confirm with the client
	MaxReasonLength       = 200
	MaxObservationsLength = 200
	MinPlateLength        = 3
	MaxPlateLength        = 10 // parkmovimientos.placa varchar(10)
	maxDescriptionLength  = 50
	maxDuration           = 366
	maxPrice              = 100000
	maxInt32              = math.MaxInt32
)

// observationsTemplate prefills the observations of a plate change; {anterior} is replaced
// by the current plate on the server and {nueva} is left for the UI to fill as the user types.
const observationsTemplate = "Cambio de placa solicitado por el cliente: {anterior} → {nueva}"

var (
	ErrNotFound            = errors.New("membership not found")
	ErrPlanNotFound        = errors.New("membership plan not found")
	ErrRateCode            = errors.New("this budget code is already used by a rate of your institution")
	ErrPlanCode            = errors.New("this budget code is already used by another membership plan")
	ErrBusy                = errors.New("this membership is busy, try again")
	// ErrDeadlock is a transaction the database rolled back as a deadlock victim: the service
	// retries it, and reports ErrBusy when every attempt lost.
	ErrDeadlock = errors.New("membership transaction rolled back by a deadlock")
	ErrNoPaidPeriod        = errors.New("the plate can only change while a paid period of the membership is current")
	ErrPlateAlreadyChanged = errors.New("the plate was already changed during the current paid period")
	ErrPlateTaken          = errors.New("this plate already has a membership")
)

// ValidationError reports invalid input; its message is safe to show to the user.
type ValidationError struct{ msg string }

func (e ValidationError) Error() string { return e.msg }

func invalid(format string, args ...any) error {
	return ValidationError{msg: fmt.Sprintf(format, args...)}
}

// LocalZone is where the parking lots are: "today" of a membership is a local date.
var LocalZone = loadZone()

func loadZone() *time.Location {
	if zone, err := time.LoadLocation("America/El_Salvador"); err == nil {
		return zone
	}
	return time.FixedZone("America/El_Salvador", -6*60*60) // no daylight saving time
}

// DayOf returns the local calendar day of an instant as a date at 00:00 UTC, the form every
// date of this package uses so that comparing days never depends on a time zone.
func DayOf(instant time.Time) time.Time {
	local := instant.In(LocalZone)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
}

// NextStart is the first day of a period chained after latestEnd (nil when the membership
// has no period yet): the day after the latest end while it is still valid, so no day is
// lost, otherwise today. It is the one chaining rule for courtesy extensions and matches
// the Java API's rule for paid sales.
func NextStart(latestEnd *time.Time, today time.Time) time.Time {
	if latestEnd != nil && !latestEnd.Before(today) {
		return latestEnd.AddDate(0, 0, 1)
	}
	return today
}

// CourtesyPeriod returns the first and last day of a courtesy extension of days days.
func CourtesyPeriod(latestEnd *time.Time, today time.Time, days int) (start, end time.Time) {
	start = NextStart(latestEnd, today)
	return start, start.AddDate(0, 0, days-1)
}

// CleanPlate keeps uppercase letters and digits only, like the app's plate parser, so
// "p-123 abc" and "P123ABC" are the same plate. It does not check the length.
func CleanPlate(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(raw) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizePlate cleans a plate and reports whether the result is a usable plate.
func NormalizePlate(raw string) (string, bool) {
	plate := CleanPlate(raw)
	n := utf8.RuneCountInString(plate)
	return plate, n >= MinPlateLength && n <= MaxPlateLength
}

// StateOf classifies a membership by its latest end: a membership is valid through the
// whole end day. daysLeft counts the days after today it still covers (0 once expired).
func StateOf(latestEnd, today time.Time) (state string, daysLeft int) {
	left := int(math.Round(latestEnd.Sub(today).Hours() / 24))
	switch {
	case left < 0:
		return StateExpired, 0
	case left <= ExpiringDays:
		return StateExpiring, left
	default:
		return StateValid, left
	}
}

// ObservationsTemplate is the prefilled observations of a plate change for a membership
// that currently has plate previous; "{nueva}" stands for the new plate.
func ObservationsTemplate(previous string) string {
	return strings.Replace(observationsTemplate, "{anterior}", previous, 1)
}

// ObservationsFor fills the template with both plates.
func ObservationsFor(previous, next string) string {
	return strings.Replace(ObservationsTemplate(previous), "{nueva}", next, 1)
}

// Plan is a membership plan an institution sells.
type Plan struct {
	ID          int
	Code        int // codigo_presup
	Description string
	Duration    int
	Unit        string // UnitMonths or UnitDays
	Price       float64
	Active      bool
}

// Normalize trims text and validates every rule of a plan.
func (p Plan) Normalize() (Plan, error) {
	if p.Code <= 0 || p.Code > maxInt32 {
		return Plan{}, invalid("codigoPresupuestario must be a positive number")
	}
	p.Description = strings.TrimSpace(p.Description)
	if p.Description == "" {
		return Plan{}, invalid("descripcion is required")
	}
	if utf8.RuneCountInString(p.Description) > maxDescriptionLength {
		return Plan{}, invalid("descripcion must have at most 50 characters")
	}
	if p.Duration < 1 || p.Duration > maxDuration {
		return Plan{}, invalid("duracion must be between 1 and 366")
	}
	p.Unit = strings.ToUpper(strings.TrimSpace(p.Unit))
	if p.Unit != UnitMonths && p.Unit != UnitDays {
		return Plan{}, invalid("unidad must be M or D")
	}
	if p.Price < 0 || p.Price > maxPrice || math.IsNaN(p.Price) {
		return Plan{}, invalid("precio must be between 0 and %d", maxPrice)
	}
	if cents := p.Price * 100; math.Abs(cents-math.Round(cents)) > 1e-6 {
		return Plan{}, invalid("precio must have at most 2 decimals")
	}
	p.Price = math.Round(p.Price*100) / 100
	return p, nil
}

// Period is one paid (compra, extension) or courtesy period of a membership.
type Period struct {
	ID              string
	Type            string
	PlanID          *int
	PlanDescription string
	Start           time.Time
	End             time.Time
	Amount          float64
	Reason          string
	User            string
	SoldAt          string // local date and time of the sale on the device, yyyy-MM-ddTHH:mm:ss
	LocationID      *uint
	Location        string
}

// Paid reports whether the period was bought (compra or extension).
func (p Period) Paid() bool { return p.Type != TypeCourtesy }

// Covers reports whether the period includes a day.
func (p Period) Covers(day time.Time) bool { return !day.Before(p.Start) && !day.After(p.End) }

// PlateRecord is one plate change of the history.
type PlateRecord struct {
	PeriodID      string
	PreviousPlate string
	NewPlate      string
	Observations  string
	User          string
	At            string // yyyy-MM-ddTHH:mm:ss
}

// Detail is a membership with its periods (oldest first) and plate history.
type Detail struct {
	ID      int
	Plate   string
	Periods []Period
	Plates  []PlateRecord
}

// LatestEnd returns the last day any period covers.
func (d Detail) LatestEnd() (time.Time, bool) {
	var end time.Time
	for i, p := range d.Periods {
		if i == 0 || p.End.After(end) {
			end = p.End
		}
	}
	return end, len(d.Periods) > 0
}

// CurrentPlan describes the plan of the latest paid period; a courtesy period has none.
func (d Detail) CurrentPlan() string {
	var best *Period
	for i := range d.Periods {
		p := &d.Periods[i]
		if !p.Paid() {
			continue
		}
		if best == nil || p.End.After(best.End) || (p.End.Equal(best.End) && p.Start.After(best.Start)) {
			best = p
		}
	}
	if best == nil {
		return ""
	}
	return best.PlanDescription
}

// CurrentPaidPeriod returns the paid period that covers today, if any.
func (d Detail) CurrentPaidPeriod(today time.Time) (Period, bool) {
	var best Period
	found := false
	for _, p := range d.Periods {
		if p.Paid() && p.Covers(today) && (!found || p.Start.After(best.Start)) {
			best, found = p, true
		}
	}
	return best, found
}

// PlateChanged reports whether the plate already changed during a paid period.
func (d Detail) PlateChanged(periodID string) bool {
	for _, r := range d.Plates {
		if r.PeriodID == periodID {
			return true
		}
	}
	return false
}
