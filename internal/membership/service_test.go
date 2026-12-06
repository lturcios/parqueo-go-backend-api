package membership

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeStore is an in-memory Store of institution 1; membership 7 has plate "P123ABC".
type fakeStore struct {
	plans      []Plan
	rateCodes  map[int]bool
	details    map[int]*Detail
	busyFirst  int   // Locked fails with busyErr this many times before running
	busyErr    error // ErrDeadlock when nil
	lockedRuns int
	taken      map[string]bool
	courtesy   []Courtesy
	changes    []PlateChange
	changeErr  error
}

func (f *fakeStore) Plans(ctx context.Context, inst int16) ([]Plan, error) { return f.plans, nil }

func (f *fakeStore) CreatePlan(ctx context.Context, inst int16, p Plan) (Plan, error) {
	if f.rateCodes[p.Code] {
		return Plan{}, ErrRateCode
	}
	for _, other := range f.plans {
		if other.Code == p.Code {
			return Plan{}, ErrPlanCode
		}
	}
	p.ID = len(f.plans) + 1
	f.plans = append(f.plans, p)
	return p, nil
}

func (f *fakeStore) UpdatePlan(ctx context.Context, inst int16, p Plan) error {
	for i := range f.plans {
		if f.plans[i].ID == p.ID {
			f.plans[i] = p
			return nil
		}
	}
	return ErrPlanNotFound
}

func (f *fakeStore) Rows(ctx context.Context, inst int16, plate string) ([]Row, error) {
	var rows []Row
	for _, d := range f.details {
		if plate != "" && !strings.Contains(d.Plate, plate) {
			continue
		}
		end, _ := d.LatestEnd()
		rows = append(rows, Row{ID: d.ID, Plate: d.Plate, End: end, PlanDescription: d.CurrentPlan()})
	}
	return rows, nil
}

func (f *fakeStore) Detail(ctx context.Context, inst int16, id int) (Detail, error) {
	d, ok := f.details[id]
	if !ok || inst != 1 {
		return Detail{}, ErrNotFound
	}
	return *d, nil
}

func (f *fakeStore) Locked(ctx context.Context, inst int16, id int, fn func(Locked) error) error {
	f.lockedRuns++
	if f.busyFirst > 0 {
		f.busyFirst--
		if f.busyErr != nil {
			return f.busyErr
		}
		return ErrDeadlock
	}
	d, ok := f.details[id]
	if !ok || inst != 1 {
		return ErrNotFound
	}
	return fn(&fakeLocked{f, d})
}

type fakeLocked struct {
	f *fakeStore
	d *Detail
}

func (l *fakeLocked) Detail(ctx context.Context) (Detail, error) { return *l.d, nil }

func (l *fakeLocked) PlateTaken(ctx context.Context, plate string) (bool, error) {
	return l.f.taken[plate], nil
}

func (l *fakeLocked) AddCourtesy(ctx context.Context, c Courtesy) error {
	l.f.courtesy = append(l.f.courtesy, c)
	l.d.Periods = append(l.d.Periods, Period{ID: c.ID, Type: TypeCourtesy, Start: c.Start, End: c.End, Reason: c.Reason, User: c.User})
	return nil
}

func (l *fakeLocked) ChangePlate(ctx context.Context, c PlateChange) error {
	if l.f.changeErr != nil {
		return l.f.changeErr
	}
	l.f.changes = append(l.f.changes, c)
	l.d.Plate = c.Next
	l.d.Plates = append(l.d.Plates, PlateRecord{PeriodID: c.PeriodID, PreviousPlate: c.Previous, NewPlate: c.Next, Observations: c.Observations, User: c.User, At: c.At})
	return nil
}

func paid(id, kind, from, to string) Period {
	planID := 1
	return Period{ID: id, Type: kind, PlanID: &planID, PlanDescription: "Monthly", Start: day(from), End: day(to), Amount: 25}
}

// newService runs on 2026-12-05 10:00 local time.
func newService(periods ...Period) (*Service, *fakeStore) {
	store := &fakeStore{
		rateCodes: map[int]bool{1001: true},
		plans:     []Plan{{ID: 1, Code: 9001, Description: "Monthly", Duration: 1, Unit: "M", Price: 25, Active: true}},
		details:   map[int]*Detail{7: {ID: 7, Plate: "P123ABC", Periods: periods}},
		taken:     map[string]bool{"TAKEN123": true},
	}
	svc := NewService(store)
	svc.Now = func() time.Time { return time.Date(2026, 12, 5, 10, 0, 0, 0, LocalZone) }
	n := 0
	svc.NewID = func() string { n++; return "id-" + string(rune('0'+n)) }
	return svc, store
}

func TestCreatePlanRejectsACodeUsedByARateOrAnotherPlan(t *testing.T) {
	svc, store := newService()
	valid := Plan{Code: 9002, Description: "Fifteen days", Duration: 15, Unit: "D", Price: 15, Active: true}

	if _, err := svc.CreatePlan(context.Background(), 1, Plan{Code: 1001, Description: "x", Duration: 1, Unit: "M"}); !errors.Is(err, ErrRateCode) {
		t.Fatalf("a rate code must be rejected, got %v", err)
	}
	if _, err := svc.CreatePlan(context.Background(), 1, Plan{Code: 9001, Description: "x", Duration: 1, Unit: "M"}); !errors.Is(err, ErrPlanCode) {
		t.Fatalf("another plan's code must be rejected, got %v", err)
	}
	created, err := svc.CreatePlan(context.Background(), 1, valid)
	if err != nil || created.ID != 2 || len(store.plans) != 2 {
		t.Fatalf("expected the plan created, got %+v %v", created, err)
	}
}

func TestUpdatePlanKeepsTheBudgetCode(t *testing.T) {
	svc, store := newService()

	updated, err := svc.UpdatePlan(context.Background(), 1, 1, Plan{Description: "Monthly VIP", Duration: 2, Unit: "M", Price: 40, Active: false})
	if err != nil {
		t.Fatalf("expected the edit to work without repeating the code, got %v", err)
	}
	if updated.Code != 9001 || store.plans[0].Description != "Monthly VIP" || store.plans[0].Active {
		t.Fatalf("unexpected stored plan %+v", store.plans[0])
	}
	var verr ValidationError
	if _, err := svc.UpdatePlan(context.Background(), 1, 1, Plan{Code: 9005, Description: "x", Duration: 1, Unit: "M"}); !errors.As(err, &verr) {
		t.Fatalf("changing the code must be rejected, got %v", err)
	}
	if _, err := svc.UpdatePlan(context.Background(), 1, 99, Plan{Description: "x", Duration: 1, Unit: "M"}); !errors.Is(err, ErrPlanNotFound) {
		t.Fatalf("expected ErrPlanNotFound, got %v", err)
	}
}

func rowsByPlate(rows []Listing) map[string]Listing {
	out := map[string]Listing{}
	for _, r := range rows {
		out[r.Plate] = r
	}
	return out
}

func TestListFiltersByStateAndDefaultsToValidAndExpiring(t *testing.T) {
	svc, store := newService(paid("a", TypeSale, "2026-11-20", "2026-12-19")) // 14 days left: vigente
	store.details[8] = &Detail{ID: 8, Plate: "SOON111", Periods: []Period{paid("b", TypeSale, "2026-11-10", "2026-12-09")}}
	store.details[9] = &Detail{ID: 9, Plate: "OLD2222", Periods: []Period{paid("c", TypeSale, "2026-10-01", "2026-10-31")}}

	cases := map[string][]string{
		"":                   {"SOON111", "P123ABC"}, // default: vigente + por_vencer, soonest end first
		StateValid:           {"P123ABC"},
		StateExpiring:        {"SOON111"},
		StateExpired:         {"OLD2222"},
		FilterAll:            {"P123ABC", "SOON111", "OLD2222"},
		"vigente,por_vencer": nil,
	}
	for state, want := range cases {
		rows, err := svc.List(context.Background(), 1, ListFilter{State: state})
		if state == "vigente,por_vencer" {
			var verr ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("an unknown estado must be rejected, got %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: %v", state, err)
		}
		var got []string
		for _, r := range rows {
			got = append(got, r.Plate)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("estado %q: expected %v, got %v", state, want, got)
		}
	}
	rows, _ := svc.List(context.Background(), 1, ListFilter{State: FilterAll})
	r := rowsByPlate(rows)["SOON111"]
	if r.State != StateExpiring || r.DaysLeft != 4 || r.PlanDescription != "Monthly" || !r.End.Equal(day("2026-12-09")) {
		t.Fatalf("unexpected listing %+v", r)
	}
}

func TestListNormalizesThePlateFilter(t *testing.T) {
	svc, _ := newService(paid("a", TypeSale, "2026-11-20", "2026-12-19"))

	rows, err := svc.List(context.Background(), 1, ListFilter{Plate: " p-123 "})
	if err != nil || len(rows) != 1 || rows[0].Plate != "P123ABC" {
		t.Fatalf("expected P123ABC, got %v %v", rows, err)
	}
}

func TestGetShowsPeriodsAndWhetherThePlateCanChange(t *testing.T) {
	svc, _ := newService(paid("p1", TypeSale, "2026-11-20", "2026-12-19"), Period{ID: "c1", Type: TypeCourtesy, Start: day("2026-12-20"), End: day("2026-12-24"), Reason: "gift"})

	view, err := svc.Get(context.Background(), 1, 7)
	if err != nil {
		t.Fatal(err)
	}
	if view.State != StateValid || view.DaysLeft != 19 || !view.End.Equal(day("2026-12-24")) || view.PlanDescription != "Monthly" {
		t.Fatalf("unexpected summary %+v", view)
	}
	if !view.PlateChange.Available || view.PlateChange.Template != "Cambio de placa solicitado por el cliente: P123ABC → {nueva}" {
		t.Fatalf("expected the plate change to be available, got %+v", view.PlateChange)
	}
	if _, err := svc.Get(context.Background(), 2, 7); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another institution must not see the membership, got %v", err)
	}
}

func TestGetPlateChangeIsUnavailableWithoutACurrentPaidPeriodOrAfterOneChange(t *testing.T) {
	svc, store := newService(Period{ID: "c1", Type: TypeCourtesy, Start: day("2026-12-01"), End: day("2026-12-24"), Reason: "gift"})
	view, _ := svc.Get(context.Background(), 1, 7)
	if view.PlateChange.Available || view.PlateChange.Reason != ErrNoPaidPeriod.Error() {
		t.Fatalf("a courtesy period alone must not allow it, got %+v", view.PlateChange)
	}

	store.details[7].Periods = []Period{paid("p1", TypeSale, "2026-11-20", "2026-12-19")}
	store.details[7].Plates = []PlateRecord{{PeriodID: "p1", PreviousPlate: "OLD", NewPlate: "P123ABC"}}
	view, _ = svc.Get(context.Background(), 1, 7)
	if view.PlateChange.Available || view.PlateChange.Reason != ErrPlateAlreadyChanged.Error() {
		t.Fatalf("one change per paid period, got %+v", view.PlateChange)
	}
}

func TestCourtesyChainsAfterTheLatestEndWhileValid(t *testing.T) {
	svc, store := newService(paid("p1", TypeSale, "2026-11-20", "2026-12-19"))

	period, err := svc.Courtesy(context.Background(), 1, 7, 10, "  Goodwill  ", "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	c := store.courtesy[0]
	if !c.Start.Equal(day("2026-12-20")) || !c.End.Equal(day("2026-12-29")) || c.Reason != "Goodwill" || c.User != "admin@example.com" || c.ID == "" {
		t.Fatalf("unexpected courtesy %+v", c)
	}
	if c.SoldAt != "2026-12-05T10:00:00" {
		t.Fatalf("the local time of the grant must be stored, got %q", c.SoldAt)
	}
	if period.Type != TypeCourtesy || period.Amount != 0 || period.PlanID != nil {
		t.Fatalf("unexpected period %+v", period)
	}
}

func TestCourtesyOfAnExpiredMembershipStartsToday(t *testing.T) {
	svc, store := newService(paid("p1", TypeSale, "2026-10-01", "2026-10-31"))

	if _, err := svc.Courtesy(context.Background(), 1, 7, 3, "Goodwill", "admin@example.com"); err != nil {
		t.Fatal(err)
	}
	if c := store.courtesy[0]; !c.Start.Equal(day("2026-12-05")) || !c.End.Equal(day("2026-12-07")) {
		t.Fatalf("unexpected courtesy %+v", c)
	}
}

func TestCourtesyValidatesDaysAndReasonAndTheMembership(t *testing.T) {
	svc, store := newService(paid("p1", TypeSale, "2026-11-20", "2026-12-19"))
	var verr ValidationError
	for name, args := range map[string]struct {
		days   int
		reason string
	}{
		"zero days":      {0, "ok"},
		"too many days":  {32, "ok"},
		"missing reason": {5, "   "},
		"long reason":    {5, strings.Repeat("r", 201)},
	} {
		if _, err := svc.Courtesy(context.Background(), 1, 7, args.days, args.reason, "a@example.com"); !errors.As(err, &verr) {
			t.Errorf("%s: expected a validation error, got %v", name, err)
		}
	}
	if _, err := svc.Courtesy(context.Background(), 2, 7, 5, "ok", "a@example.com"); !errors.Is(err, ErrNotFound) {
		t.Errorf("another institution's membership must be 404, got %v", err)
	}
	if len(store.courtesy) != 0 {
		t.Fatalf("nothing may be stored for invalid requests, got %+v", store.courtesy)
	}
}

func TestLockWaitTimeoutIsNotRetried(t *testing.T) {
	svc, store := newService(paid("p1", TypeSale, "2026-11-20", "2026-12-19"))
	store.busyFirst, store.busyErr = 1, ErrBusy
	if _, err := svc.Courtesy(context.Background(), 1, 7, 5, "ok", "a@example.com"); !errors.Is(err, ErrBusy) {
		t.Fatalf("expected ErrBusy, got %v", err)
	}
	if store.lockedRuns != 1 {
		t.Fatalf("a lock wait timeout must answer at once, got %d attempts", store.lockedRuns)
	}
	store.busyFirst, store.lockedRuns = 1, 0
	if _, err := svc.ChangePlate(context.Background(), 1, 7, changeRequest("XYZ987", "obs")); !errors.Is(err, ErrBusy) || store.lockedRuns != 1 {
		t.Fatalf("plate change: expected one attempt and ErrBusy, got %d, %v", store.lockedRuns, err)
	}
}

func TestLockedWorkRetriesThreeTimesOnDeadlocks(t *testing.T) {
	svc, store := newService(paid("p1", TypeSale, "2026-11-20", "2026-12-19"))
	store.busyFirst = 2
	if _, err := svc.Courtesy(context.Background(), 1, 7, 5, "ok", "a@example.com"); err != nil {
		t.Fatalf("two lock conflicts must be retried, got %v", err)
	}
	if store.lockedRuns != 3 {
		t.Fatalf("expected 3 attempts, got %d", store.lockedRuns)
	}

	store.busyFirst = 5
	store.lockedRuns = 0
	if _, err := svc.Courtesy(context.Background(), 1, 7, 5, "ok", "a@example.com"); !errors.Is(err, ErrBusy) {
		t.Fatalf("expected ErrBusy after 3 attempts, got %v", err)
	}
	if store.lockedRuns != 3 {
		t.Fatalf("expected 3 attempts, got %d", store.lockedRuns)
	}
}

func changeRequest(plate, obs string) PlateChangeRequest {
	return PlateChangeRequest{NewPlate: plate, Observations: obs, User: "admin@example.com"}
}

func TestChangePlateRecordsTheHistoryOnTheCurrentPaidPeriod(t *testing.T) {
	svc, store := newService(paid("p1", TypeSale, "2026-11-20", "2026-12-19"), paid("p2", TypeExtension, "2026-12-20", "2027-01-19"))

	record, err := svc.ChangePlate(context.Background(), 1, 7, changeRequest("xyz-987", " Changed car "))
	if err != nil {
		t.Fatal(err)
	}
	c := store.changes[0]
	if c.PeriodID != "p1" || c.Previous != "P123ABC" || c.Next != "XYZ987" || c.Observations != "Changed car" || c.User != "admin@example.com" {
		t.Fatalf("unexpected change %+v", c)
	}
	if record.NewPlate != "XYZ987" || store.details[7].Plate != "XYZ987" {
		t.Fatalf("unexpected record %+v", record)
	}
}

func TestChangePlateRules(t *testing.T) {
	var verr ValidationError
	svc, store := newService(paid("p1", TypeSale, "2026-11-20", "2026-12-19"))

	if _, err := svc.ChangePlate(context.Background(), 1, 7, changeRequest("p-123abc", "same")); !errors.As(err, &verr) {
		t.Errorf("the same plate must be a validation error, got %v", err)
	}
	if _, err := svc.ChangePlate(context.Background(), 1, 7, changeRequest("--", "bad plate")); !errors.As(err, &verr) {
		t.Errorf("an unusable plate must be a validation error, got %v", err)
	}
	if _, err := svc.ChangePlate(context.Background(), 1, 7, changeRequest("XYZ987", "  ")); !errors.As(err, &verr) {
		t.Errorf("observations are required, got %v", err)
	}
	if _, err := svc.ChangePlate(context.Background(), 1, 7, changeRequest("XYZ987", strings.Repeat("o", 201))); !errors.As(err, &verr) {
		t.Errorf("observations are limited to 200 characters, got %v", err)
	}
	if _, err := svc.ChangePlate(context.Background(), 1, 7, changeRequest("taken-123", "taken")); !errors.Is(err, ErrPlateTaken) {
		t.Errorf("a plate with a membership must be ErrPlateTaken, got %v", err)
	}
	store.changeErr = ErrPlateTaken // lost the race for the unique key
	if _, err := svc.ChangePlate(context.Background(), 1, 7, changeRequest("XYZ987", "race")); !errors.Is(err, ErrPlateTaken) {
		t.Errorf("a unique key violation must surface as ErrPlateTaken, got %v", err)
	}
	if len(store.changes) != 0 {
		t.Fatalf("nothing may change in these cases, got %+v", store.changes)
	}
}

func TestChangePlateOnlyOncePerPaidPeriodAndOnlyWhileOneIsCurrent(t *testing.T) {
	svc, store := newService(paid("p1", TypeSale, "2026-11-20", "2026-12-19"))
	if _, err := svc.ChangePlate(context.Background(), 1, 7, changeRequest("XYZ987", "first")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ChangePlate(context.Background(), 1, 7, changeRequest("QWE456", "second")); !errors.Is(err, ErrPlateAlreadyChanged) {
		t.Fatalf("expected ErrPlateAlreadyChanged, got %v", err)
	}

	svc2, _ := newService(paid("p0", TypeSale, "2026-10-01", "2026-10-31"), Period{ID: "c1", Type: TypeCourtesy, Start: day("2026-12-01"), End: day("2026-12-24"), Reason: "gift"})
	if _, err := svc2.ChangePlate(context.Background(), 1, 7, changeRequest("XYZ987", "expired")); !errors.Is(err, ErrNoPaidPeriod) {
		t.Fatalf("a courtesy period alone must not allow a change, got %v", err)
	}

	store.details[7].Periods = append(store.details[7].Periods, paid("p2", TypeExtension, "2026-12-20", "2027-01-19"))
	store.details[7].Periods[0].End = day("2026-12-04") // p1 ended; p2 has not started: no current paid period
	store.details[7].Periods[0].Start = day("2026-11-05")
	if _, err := svc.ChangePlate(context.Background(), 1, 7, changeRequest("QWE456", "gap")); !errors.Is(err, ErrNoPaidPeriod) {
		t.Fatalf("expected ErrNoPaidPeriod between periods, got %v", err)
	}
}
