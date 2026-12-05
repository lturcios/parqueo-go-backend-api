package rates

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits of the parktarifas columns and sane business bounds.
const (
	maxDescriptionLength = 50  // descripcion varchar(50)
	maxReferenceLength   = 200 // referencia varchar(200)
	maxTiers             = 50
	maxTierUnit          = 100000
	maxPrice             = 100000
	maxTolerance         = 24 * 60
	maxInt32             = math.MaxInt32
)

// otherIncomeMinIcon is the first iconfile of "otros ingresos"; vehicles have no icon or up to 10.
const otherIncomeMinIcon = 11

var (
	ErrNotFound = errors.New("rate not found")
	ErrExists   = errors.New("this rate code is already current at this location")
	ErrInUse    = errors.New("vehicles still inside use this rate")
	ErrLocation = errors.New("the location does not belong to your institution")
	ErrBusy     = errors.New("someone else is changing this rate, try again")
	ErrPlanCode = errors.New("this budget code belongs to a membership plan of your institution")
)

// ValidationError reports invalid input; its message is safe to show to the user.
type ValidationError struct{ msg string }

func (e ValidationError) Error() string { return e.msg }

func invalid(format string, args ...any) error {
	return ValidationError{msg: fmt.Sprintf(format, args...)}
}

// Code is a current rate code of a location with its tiers.
type Code struct {
	Code        int
	Description string
	Period      string
	Tolerance   int
	IconFile    *int
	Reference   string
	Vigencia    time.Time
	Tiers       []Tier
}

// OtherIncome reports whether the code is an "otros ingresos" rate rather than a vehicle rate.
func (c Code) OtherIncome() bool { return IsOtherIncome(c.IconFile) }

// IsOtherIncome reports whether an iconfile belongs to "otros ingresos".
func IsOtherIncome(icon *int) bool { return icon != nil && *icon >= otherIncomeMinIcon }

// Draft is the input to create or replace a rate code.
type Draft struct {
	Code        int
	Description string
	Period      string
	Tolerance   int
	IconFile    *int
	Reference   string
	Tiers       []Tier
}

// Normalize trims text and validates every rule of a rate code.
func (d Draft) Normalize() (Draft, error) {
	if d.Code <= 0 || d.Code > maxInt32 {
		return Draft{}, invalid("codigo_presup must be a positive number")
	}
	d.Description = strings.TrimSpace(d.Description)
	if d.Description == "" {
		return Draft{}, invalid("description is required")
	}
	if utf8.RuneCountInString(d.Description) > maxDescriptionLength {
		return Draft{}, invalid("description must have at most 50 characters")
	}
	d.Reference = strings.TrimSpace(d.Reference)
	if utf8.RuneCountInString(d.Reference) > maxReferenceLength {
		return Draft{}, invalid("reference must have at most 200 characters")
	}
	if d.IconFile != nil && (*d.IconFile < 1 || *d.IconFile > maxInt32) {
		return Draft{}, invalid("iconfile must be empty or a positive number")
	}
	plan, err := Plan{Period: d.Period, Tolerance: d.Tolerance, Tiers: d.Tiers}.validate()
	if err != nil {
		return Draft{}, err
	}
	d.Period, d.Tiers = plan.Period, plan.Tiers
	return d, nil
}

// validate checks the charging rules of a plan and returns it with tiers sorted.
func (p Plan) validate() (Plan, error) {
	p.Period = strings.ToUpper(strings.TrimSpace(p.Period))
	if p.Period != PeriodHour && p.Period != PeriodDay {
		return Plan{}, invalid("periodo must be H or D")
	}
	if p.Tolerance < 0 || p.Tolerance > maxTolerance {
		return Plan{}, invalid("tolerance must be between 0 and 1440 minutes")
	}
	if len(p.Tiers) == 0 {
		return Plan{}, invalid("at least one tier is required")
	}
	if len(p.Tiers) > maxTiers {
		return Plan{}, invalid("at most 50 tiers are allowed")
	}
	tiers := append([]Tier(nil), p.Tiers...)
	sort.SliceStable(tiers, func(i, j int) bool { return tiers[i].Min < tiers[j].Min })
	next := 1
	for i, t := range tiers {
		if t.Min != next {
			if i == 0 {
				return Plan{}, invalid("the first tier must start at 1")
			}
			return Plan{}, invalid("tier %d must start at %d (no gaps or overlaps)", i+1, next)
		}
		if t.Max < t.Min || t.Max > maxTierUnit {
			return Plan{}, invalid("tier %d must end between %d and %d", i+1, t.Min, maxTierUnit)
		}
		if t.Price < 0 || t.Price > maxPrice || math.IsNaN(t.Price) {
			return Plan{}, invalid("tier %d price must be between 0 and %d", i+1, maxPrice)
		}
		if cents := t.Price * 100; math.Abs(cents-math.Round(cents)) > 1e-6 {
			return Plan{}, invalid("tier %d price must have at most 2 decimals", i+1)
		}
		tiers[i].Price = math.Round(t.Price*100) / 100
		next = t.Max + 1
	}
	p.Tiers = tiers
	return p, nil
}

// Example is the charge of a stay of the given minutes.
type Example struct {
	Minutes int
	Amount  float64
}

// Preview validates the charging rules and returns what typical stays would cost, so an
// admin can check the tiers before saving. Custom minutes replace the default stays.
func Preview(period string, tolerance int, tiers []Tier, minutes []int) ([]Example, error) {
	plan, err := Plan{Period: period, Tolerance: tolerance, Tiers: tiers}.validate()
	if err != nil {
		return nil, err
	}
	if len(minutes) == 0 {
		minutes = defaultStays(plan)
	}
	if len(minutes) > 20 {
		return nil, invalid("at most 20 stays can be previewed")
	}
	examples := make([]Example, 0, len(minutes))
	for _, m := range minutes {
		if m < 1 || m > 366*24*60 {
			return nil, invalid("stays must be between 1 minute and one year")
		}
		examples = append(examples, Example{Minutes: m, Amount: plan.Amount(m)})
	}
	return examples, nil
}

func defaultStays(p Plan) []int {
	stays := []int{30, 60, 61, 120, 180, 300, 720, 1440}
	if p.Period == PeriodDay {
		stays = []int{60, 720, 1440, 1441, 2880, 4320, 10080}
	}
	if p.Tolerance > 0 {
		stays = append(stays, p.Tolerance, p.Tolerance+1)
	}
	sort.Ints(stays)
	out := stays[:0]
	for i, s := range stays {
		if i == 0 || s != stays[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// Store reads and versions parktarifas rows.
type Store interface {
	// PlanCodeInUse reports whether a membership plan of the institution uses the budget code:
	// the POS treats a plan code as a free exit, so a rate must never share it.
	PlanCodeInUse(ctx context.Context, institutionID int16, code int) (bool, error)
	// LocationInInstitution reports whether a location belongs to an institution.
	LocationInInstitution(ctx context.Context, locationID uint, institutionID int16) (bool, error)
	// Current returns the current (vigente=1) codes of a location.
	Current(ctx context.Context, locationID uint) ([]Code, error)
	// Create inserts the tiers of a new current code, or returns ErrExists.
	Create(ctx context.Context, institutionID int16, locationID uint, d Draft, vigencia time.Time) error
	// Replace sets the current tiers of a code to vigente=0 and inserts the new ones in one
	// transaction, or returns ErrNotFound when the code is not current at the location.
	Replace(ctx context.Context, institutionID int16, locationID uint, d Draft, vigencia time.Time) error
	// Deactivate sets the current tiers of a code to vigente=0, or returns ErrNotFound, or
	// ErrInUse while open vehicle movements of the location use the code.
	Deactivate(ctx context.Context, locationID uint, code int) error
}

// Service applies the rate management rules for admins of an institution.
type Service struct {
	store Store
	now   func() time.Time
}

func NewService(store Store) *Service {
	return &Service{store: store, now: time.Now}
}

func (s *Service) checkLocation(ctx context.Context, institutionID int16, locationID uint) error {
	if locationID == 0 {
		return invalid("ubicacion_id is required")
	}
	ok, err := s.store.LocationInInstitution(ctx, locationID, institutionID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrLocation
	}
	return nil
}

// List returns the current codes of a location of the institution.
func (s *Service) List(ctx context.Context, institutionID int16, locationID uint) ([]Code, error) {
	if err := s.checkLocation(ctx, institutionID, locationID); err != nil {
		return nil, err
	}
	return s.store.Current(ctx, locationID)
}

// Today returns the vigencia a version saved now gets, as YYYY-MM-DD.
func (s *Service) Today() string { return s.today().Format("2006-01-02") }

// today returns the vigencia of a new version: the current local date.
func (s *Service) today() time.Time {
	now := s.now()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

// Create adds a new current code to a location.
func (s *Service) Create(ctx context.Context, institutionID int16, locationID uint, d Draft) (Draft, error) {
	if err := s.checkLocation(ctx, institutionID, locationID); err != nil {
		return Draft{}, err
	}
	d, err := d.Normalize()
	if err != nil {
		return Draft{}, err
	}
	if err := s.checkPlanCode(ctx, institutionID, d.Code); err != nil {
		return Draft{}, err
	}
	return d, s.store.Create(ctx, institutionID, locationID, d, s.today())
}

// Replace publishes a new version of a current code; the code itself never changes because
// open tickets reference it.
func (s *Service) Replace(ctx context.Context, institutionID int16, locationID uint, code int, d Draft) (Draft, error) {
	if err := s.checkLocation(ctx, institutionID, locationID); err != nil {
		return Draft{}, err
	}
	d.Code = code
	d, err := d.Normalize()
	if err != nil {
		return Draft{}, err
	}
	if err := s.checkPlanCode(ctx, institutionID, d.Code); err != nil {
		return Draft{}, err
	}
	return d, s.store.Replace(ctx, institutionID, locationID, d, s.today())
}

// Deactivate retires a current code of a location.
func (s *Service) Deactivate(ctx context.Context, institutionID int16, locationID uint, code int) error {
	if err := s.checkLocation(ctx, institutionID, locationID); err != nil {
		return err
	}
	return s.store.Deactivate(ctx, locationID, code)
}

// checkPlanCode rejects a rate code that a membership plan of the institution uses.
func (s *Service) checkPlanCode(ctx context.Context, institutionID int16, code int) error {
	inUse, err := s.store.PlanCodeInUse(ctx, institutionID, code)
	if err != nil {
		return err
	}
	if inUse {
		return ErrPlanCode
	}
	return nil
}
