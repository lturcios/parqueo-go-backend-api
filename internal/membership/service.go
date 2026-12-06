package membership

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// lockAttempts is how many times locked work runs when it is a deadlock victim, like the
// Java API's sale. A lock wait timeout is not retried: it already waited its full bound.
const lockAttempts = 3

// Row is a membership of the list with its latest end and the plan of its latest paid period.
type Row struct {
	ID              int
	Plate           string
	End             time.Time
	PlanDescription string
}

// Courtesy is a courtesy period to insert: no plan, amount 0, no location.
type Courtesy struct {
	ID     string
	Start  time.Time
	End    time.Time
	Reason string
	User   string
	SoldAt string // local date and time, yyyy-MM-ddTHH:mm:ss
}

// PlateChange is a plate change to apply to the locked membership.
type PlateChange struct {
	PeriodID     string
	Previous     string
	Next         string
	Observations string
	User         string
	At           string // local date and time, yyyy-MM-ddTHH:mm:ss
}

// Store reads and writes the membership tables of an institution.
type Store interface {
	Plans(ctx context.Context, institutionID int16) ([]Plan, error)
	// CreatePlan inserts the plan, or returns ErrRateCode when a rate of the institution uses
	// its budget code or ErrPlanCode when another plan does. The check and the insert run in
	// one transaction serialized per institution, so two creations of one code cannot both win.
	CreatePlan(ctx context.Context, institutionID int16, p Plan) (Plan, error)
	// UpdatePlan rewrites every field of the plan but its code, or returns ErrPlanNotFound.
	UpdatePlan(ctx context.Context, institutionID int16, p Plan) error
	// Rows lists the memberships of the institution whose plate contains plate (every one
	// when empty).
	Rows(ctx context.Context, institutionID int16, plate string) ([]Row, error)
	// Detail returns a membership of the institution, or ErrNotFound.
	Detail(ctx context.Context, institutionID int16, id int) (Detail, error)
	// Locked runs fn in one transaction that holds the membership row locked (SELECT ... FOR
	// UPDATE), like the Java API's sale, so concurrent uploads and web changes of one plate
	// are serialized. It returns ErrNotFound for a membership of another institution,
	// ErrDeadlock when the transaction was a deadlock victim and ErrBusy when the lock wait
	// timed out (a short, bounded wait).
	Locked(ctx context.Context, institutionID int16, id int, fn func(Locked) error) error
}

// Locked is the membership row locked by Store.Locked.
type Locked interface {
	Detail(ctx context.Context) (Detail, error)
	// PlateTaken reports whether another membership of the institution has the plate.
	PlateTaken(ctx context.Context, plate string) (bool, error)
	AddCourtesy(ctx context.Context, c Courtesy) error
	// ChangePlate updates the plate and inserts the history row. It returns ErrPlateTaken or
	// ErrPlateAlreadyChanged when a unique key rejects it.
	ChangePlate(ctx context.Context, c PlateChange) error
}

// Service applies the membership rules for the staff of an institution.
type Service struct {
	store Store
	// Now and NewID are replaceable for tests.
	Now   func() time.Time
	NewID func() string
}

func NewService(store Store) *Service {
	return &Service{store: store, Now: time.Now, NewID: newID}
}

// newID returns a random UUID (version 4), the id format of the periods the POS creates.
func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // the system random source failing is not recoverable
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (s *Service) today() time.Time { return DayOf(s.Now()) }

func (s *Service) localTime() string { return s.Now().In(LocalZone).Format("2006-01-02T15:04:05") }

// Plans lists every plan of the institution, active or not.
func (s *Service) Plans(ctx context.Context, institutionID int16) ([]Plan, error) {
	return s.store.Plans(ctx, institutionID)
}

// CreatePlan adds a plan. Its budget code must not belong to a rate or another plan of the
// institution: the POS treats a plan code as a free exit.
func (s *Service) CreatePlan(ctx context.Context, institutionID int16, p Plan) (Plan, error) {
	p.ID = 0
	p, err := p.Normalize()
	if err != nil {
		return Plan{}, err
	}
	return s.store.CreatePlan(ctx, institutionID, p)
}

// UpdatePlan rewrites a plan. The budget code is fixed: movements already carry it. The
// code may be omitted (0) in the request.
func (s *Service) UpdatePlan(ctx context.Context, institutionID int16, id int, p Plan) (Plan, error) {
	plans, err := s.store.Plans(ctx, institutionID)
	if err != nil {
		return Plan{}, err
	}
	var current *Plan
	for i := range plans {
		if plans[i].ID == id {
			current = &plans[i]
		}
	}
	if current == nil {
		return Plan{}, ErrPlanNotFound
	}
	if p.Code != 0 && p.Code != current.Code {
		return Plan{}, invalid("the budget code of a plan cannot change; create a new plan instead")
	}
	p.ID, p.Code = id, current.Code
	p, err = p.Normalize()
	if err != nil {
		return Plan{}, err
	}
	return p, s.store.UpdatePlan(ctx, institutionID, p)
}

// ListFilter selects memberships by state (empty means valid and expiring) and by plate.
type ListFilter struct {
	State string
	Plate string
}

// Listing is a membership of the list.
type Listing struct {
	ID              int
	Plate           string
	End             time.Time
	State           string
	DaysLeft        int
	PlanDescription string
}

// List returns the memberships of the institution matching the filter: the ones about to
// end first when listing current memberships, the most recent end first otherwise.
func (s *Service) List(ctx context.Context, institutionID int16, f ListFilter) ([]Listing, error) {
	state := strings.TrimSpace(f.State)
	switch state {
	case "", StateValid, StateExpiring, StateExpired, FilterAll:
	default:
		return nil, invalid("estado must be vigente, por_vencer, vencida or todas")
	}
	rows, err := s.store.Rows(ctx, institutionID, CleanPlate(f.Plate))
	if err != nil {
		return nil, err
	}
	today := s.today()
	out := make([]Listing, 0, len(rows))
	for _, r := range rows {
		st, left := StateOf(r.End, today)
		keep := state == FilterAll || st == state || (state == "" && st != StateExpired)
		if keep {
			out = append(out, Listing{ID: r.ID, Plate: r.Plate, End: r.End, State: st, DaysLeft: left, PlanDescription: r.PlanDescription})
		}
	}
	endingSoonFirst := state == "" || state == StateValid || state == StateExpiring
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.End.Equal(b.End) {
			return a.End.Before(b.End) == endingSoonFirst
		}
		return a.Plate < b.Plate
	})
	return out, nil
}

// PlateChangeInfo tells the UI whether the plate can change now and what to prefill.
type PlateChangeInfo struct {
	Available bool
	Reason    string // why not, when unavailable
	Template  string // observations prefill; "{nueva}" is the new plate
}

// View is a membership with its summary, periods, plate history and plate change status.
type View struct {
	Detail
	End             time.Time
	State           string
	DaysLeft        int
	PlanDescription string
	PlateChange     PlateChangeInfo
}

// plateChangeStatus applies the plate change rules to a loaded membership: it needs a paid
// period covering today, and one change per paid period. It returns that period too.
func plateChangeStatus(d Detail, today time.Time) (Period, error) {
	period, ok := d.CurrentPaidPeriod(today)
	switch {
	case !ok:
		return Period{}, ErrNoPaidPeriod
	case d.PlateChanged(period.ID):
		return Period{}, ErrPlateAlreadyChanged
	}
	return period, nil
}

// Get returns a membership of the institution.
func (s *Service) Get(ctx context.Context, institutionID int16, id int) (View, error) {
	d, err := s.store.Detail(ctx, institutionID, id)
	if err != nil {
		return View{}, err
	}
	today := s.today()
	v := View{Detail: d, PlanDescription: d.CurrentPlan()}
	if end, ok := d.LatestEnd(); ok {
		v.End = end
		v.State, v.DaysLeft = StateOf(end, today)
	}
	v.PlateChange.Template = ObservationsTemplate(d.Plate)
	if _, err := plateChangeStatus(d, today); err != nil {
		v.PlateChange.Reason = err.Error()
	} else {
		v.PlateChange.Available = true
	}
	return v, nil
}

// locked runs fn under the membership lock, retrying only when the transaction is a
// deadlock victim. A lock wait timeout answers ErrBusy right away.
func (s *Service) locked(ctx context.Context, institutionID int16, id int, fn func(Locked) error) error {
	for attempt := 1; ; attempt++ {
		err := s.store.Locked(ctx, institutionID, id, fn)
		if !errors.Is(err, ErrDeadlock) {
			return err
		}
		if attempt >= lockAttempts {
			return ErrBusy
		}
	}
}

// Courtesy grants days free days chained after the membership's latest end. It does not
// count for the limit of paid periods ahead.
func (s *Service) Courtesy(ctx context.Context, institutionID int16, id, days int, reason, user string) (Period, error) {
	if days < 1 || days > MaxCourtesyDays {
		return Period{}, invalid("dias must be between 1 and %d", MaxCourtesyDays)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return Period{}, invalid("motivo is required")
	}
	if utf8.RuneCountInString(reason) > MaxReasonLength {
		return Period{}, invalid("motivo must have at most %d characters", MaxReasonLength)
	}
	var granted Period
	err := s.locked(ctx, institutionID, id, func(tx Locked) error {
		d, err := tx.Detail(ctx)
		if err != nil {
			return err
		}
		var latest *time.Time
		if end, ok := d.LatestEnd(); ok {
			latest = &end
		}
		start, end := CourtesyPeriod(latest, s.today(), days)
		c := Courtesy{ID: s.NewID(), Start: start, End: end, Reason: reason, User: user, SoldAt: s.localTime()}
		if err := tx.AddCourtesy(ctx, c); err != nil {
			return err
		}
		granted = Period{ID: c.ID, Type: TypeCourtesy, Start: start, End: end, Reason: reason, User: user, SoldAt: c.SoldAt}
		return nil
	})
	return granted, err
}

// PlateChangeRequest is the input of a plate change.
type PlateChangeRequest struct {
	NewPlate     string
	Observations string
	User         string
}

// ChangePlate moves the membership to another plate, once per paid period and only while a
// paid period is current.
func (s *Service) ChangePlate(ctx context.Context, institutionID int16, id int, req PlateChangeRequest) (PlateRecord, error) {
	next, ok := NormalizePlate(req.NewPlate)
	if !ok {
		return PlateRecord{}, invalid("placaNueva must have between %d and %d letters or digits", MinPlateLength, MaxPlateLength)
	}
	obs := strings.TrimSpace(req.Observations)
	if obs == "" {
		return PlateRecord{}, invalid("observaciones is required")
	}
	if utf8.RuneCountInString(obs) > MaxObservationsLength {
		return PlateRecord{}, invalid("observaciones must have at most %d characters", MaxObservationsLength)
	}
	var record PlateRecord
	err := s.locked(ctx, institutionID, id, func(tx Locked) error {
		d, err := tx.Detail(ctx)
		if err != nil {
			return err
		}
		if next == d.Plate {
			return invalid("the new plate is the same as the current plate")
		}
		period, err := plateChangeStatus(d, s.today())
		if err != nil {
			return err
		}
		taken, err := tx.PlateTaken(ctx, next)
		if err != nil {
			return err
		}
		if taken {
			return ErrPlateTaken
		}
		c := PlateChange{PeriodID: period.ID, Previous: d.Plate, Next: next, Observations: obs, User: req.User, At: s.localTime()}
		if err := tx.ChangePlate(ctx, c); err != nil {
			return err
		}
		record = PlateRecord{PeriodID: c.PeriodID, PreviousPlate: c.Previous, NewPlate: c.Next, Observations: c.Observations, User: c.User, At: c.At}
		return nil
	})
	return record, err
}
