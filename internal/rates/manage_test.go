package rates

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func icon(v int) *int { return &v }

func validDraft() Draft {
	return Draft{
		Code: 1211300101, Description: "  VEHICULO LIVIANO ", Period: "h", Tolerance: 10, IconFile: icon(1), Reference: " Acuerdo 12 ",
		Tiers: []Tier{{Min: 2, Max: 999, Price: 0.5}, {Min: 1, Max: 1, Price: 1}},
	}
}

func TestNormalizeTrimsSortsAndUppercases(t *testing.T) {
	d, err := validDraft().Normalize()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if d.Description != "VEHICULO LIVIANO" || d.Reference != "Acuerdo 12" || d.Period != "H" {
		t.Fatalf("unexpected text fields %+v", d)
	}
	if d.Tiers[0].Min != 1 || d.Tiers[1].Min != 2 {
		t.Fatalf("expected tiers sorted by minimum, got %+v", d.Tiers)
	}
}

func TestNormalizeRejectsInvalidRates(t *testing.T) {
	cases := map[string]func(*Draft){
		"zero code":            func(d *Draft) { d.Code = 0 },
		"huge code":            func(d *Draft) { d.Code = 1 << 40 },
		"missing description":  func(d *Draft) { d.Description = "  " },
		"long description":     func(d *Draft) { d.Description = strings.Repeat("d", 51) },
		"long reference":       func(d *Draft) { d.Reference = strings.Repeat("r", 201) },
		"zero icon":            func(d *Draft) { d.IconFile = icon(0) },
		"unknown period":       func(d *Draft) { d.Period = "M" },
		"negative tolerance":   func(d *Draft) { d.Tolerance = -1 },
		"tolerance over a day": func(d *Draft) { d.Tolerance = 1441 },
		"no tiers":             func(d *Draft) { d.Tiers = nil },
		"first tier not at 1":  func(d *Draft) { d.Tiers = []Tier{{Min: 2, Max: 5, Price: 1}} },
		"gap":                  func(d *Draft) { d.Tiers = []Tier{{Min: 1, Max: 1, Price: 1}, {Min: 3, Max: 9, Price: 1}} },
		"overlap":              func(d *Draft) { d.Tiers = []Tier{{Min: 1, Max: 3, Price: 1}, {Min: 3, Max: 9, Price: 1}} },
		"max below min":        func(d *Draft) { d.Tiers = []Tier{{Min: 1, Max: 0, Price: 1}} },
		"negative price":       func(d *Draft) { d.Tiers = []Tier{{Min: 1, Max: 9, Price: -0.25}} },
		"three decimals":       func(d *Draft) { d.Tiers = []Tier{{Min: 1, Max: 9, Price: 0.125}} },
		"too many tiers": func(d *Draft) {
			d.Tiers = nil
			for i := 1; i <= 51; i++ {
				d.Tiers = append(d.Tiers, Tier{Min: i, Max: i, Price: 1})
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			d := validDraft()
			mutate(&d)
			_, err := d.Normalize()
			var verr ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("expected a validation error, got %v", err)
			}
		})
	}
}

func TestNormalizeAcceptsFreeTiersAndEmptyIcon(t *testing.T) {
	d := validDraft()
	d.IconFile = nil
	d.Tiers = []Tier{{Min: 1, Max: 1, Price: 0}, {Min: 2, Max: 99999, Price: 0.35}}
	if _, err := d.Normalize(); err != nil {
		t.Fatalf("expected valid draft, got %v", err)
	}
}

func TestOtherIncomeIsIconAboveTen(t *testing.T) {
	for _, c := range []struct {
		icon *int
		want bool
	}{{nil, false}, {icon(1), false}, {icon(10), false}, {icon(11), true}, {icon(25), true}} {
		if got := IsOtherIncome(c.icon); got != c.want {
			t.Errorf("IsOtherIncome(%v) = %v, want %v", c.icon, got, c.want)
		}
	}
}

func TestPreviewShowsToleranceBoundaryAndTypicalStays(t *testing.T) {
	examples, err := Preview("H", 10, []Tier{{Min: 1, Max: 1, Price: 1}, {Min: 2, Max: 999, Price: 0.5}}, nil)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	got := map[int]float64{}
	for _, e := range examples {
		got[e.Minutes] = e.Amount
	}
	want := map[int]float64{10: 0, 11: 1, 60: 1, 61: 1.5, 180: 2}
	for m, amount := range want {
		if a, ok := got[m]; !ok || a != amount {
			t.Errorf("%d minutes: got %v (present %v), want %.2f", m, a, ok, amount)
		}
	}
}

func TestPreviewValidatesRulesAndStays(t *testing.T) {
	var verr ValidationError
	if _, err := Preview("X", 0, []Tier{{Min: 1, Max: 1, Price: 1}}, nil); !errors.As(err, &verr) {
		t.Fatalf("bad period: expected a validation error, got %v", err)
	}
	if _, err := Preview("D", 0, []Tier{{Min: 1, Max: 1, Price: 1}}, []int{0}); !errors.As(err, &verr) {
		t.Fatalf("zero stay: expected a validation error, got %v", err)
	}
	examples, err := Preview("D", 0, []Tier{{Min: 1, Max: 1, Price: 10}, {Min: 2, Max: 9, Price: 8}}, []int{1441})
	if err != nil || len(examples) != 1 || examples[0].Amount != 18 {
		t.Fatalf("custom stay: got %v, %v", examples, err)
	}
}

// fakeStore records calls and mimics the Store contract.
type fakeStore struct {
	planCodes map[int]bool
	locations map[uint]int16
	current   map[uint]map[int]Code
	vigencia  time.Time
	replaced  *Draft
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		locations: map[uint]int16{8: 1, 20: 2},
		current:   map[uint]map[int]Code{8: {1002: {Code: 1002, Description: "MOTO"}}},
	}
}

func (f *fakeStore) LocationInInstitution(ctx context.Context, locationID uint, institutionID int16) (bool, error) {
	inst, ok := f.locations[locationID]
	return ok && inst == institutionID, nil
}

func (f *fakeStore) PlanCodeInUse(ctx context.Context, institutionID int16, code int) (bool, error) {
	return f.planCodes[code], nil
}

func (f *fakeStore) Current(ctx context.Context, locationID uint) ([]Code, error) {
	var out []Code
	for _, c := range f.current[locationID] {
		out = append(out, c)
	}
	return out, nil
}

func (f *fakeStore) Create(ctx context.Context, institutionID int16, locationID uint, d Draft, vigencia time.Time) error {
	if _, ok := f.current[locationID][d.Code]; ok {
		return ErrExists
	}
	f.vigencia = vigencia
	return nil
}

func (f *fakeStore) Replace(ctx context.Context, institutionID int16, locationID uint, d Draft, vigencia time.Time) error {
	if _, ok := f.current[locationID][d.Code]; !ok {
		return ErrNotFound
	}
	f.replaced, f.vigencia = &d, vigencia
	return nil
}

func (f *fakeStore) Deactivate(ctx context.Context, locationID uint, code int) error {
	if _, ok := f.current[locationID][code]; !ok {
		return ErrNotFound
	}
	return nil
}

func testService(store Store) *Service {
	return &Service{store: store, now: func() time.Time { return time.Date(2026, 12, 4, 21, 30, 0, 0, time.Local) }}
}

func TestServiceRejectsLocationsOfAnotherInstitution(t *testing.T) {
	svc := testService(newFakeStore())
	ctx := context.Background()
	if _, err := svc.List(ctx, 1, 20); !errors.Is(err, ErrLocation) {
		t.Fatalf("list: expected ErrLocation, got %v", err)
	}
	if _, err := svc.Create(ctx, 1, 20, validDraft()); !errors.Is(err, ErrLocation) {
		t.Fatalf("create: expected ErrLocation, got %v", err)
	}
	if _, err := svc.Replace(ctx, 1, 20, 1002, validDraft()); !errors.Is(err, ErrLocation) {
		t.Fatalf("replace: expected ErrLocation, got %v", err)
	}
	if err := svc.Deactivate(ctx, 1, 20, 1002); !errors.Is(err, ErrLocation) {
		t.Fatalf("deactivate: expected ErrLocation, got %v", err)
	}
	var verr ValidationError
	if _, err := svc.List(ctx, 1, 0); !errors.As(err, &verr) {
		t.Fatalf("missing location: expected a validation error, got %v", err)
	}
}

func TestReplaceKeepsTheCodeOfThePathAndDatesTheVersionToday(t *testing.T) {
	store := newFakeStore()
	d := validDraft()
	d.Code = 9999 // ignored: open tickets reference the code

	if _, err := testService(store).Replace(context.Background(), 1, 8, 1002, d); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if store.replaced.Code != 1002 {
		t.Fatalf("expected code 1002, got %d", store.replaced.Code)
	}
	if got := store.vigencia.Format("2006-01-02"); got != "2026-12-04" {
		t.Fatalf("expected vigencia 2026-12-04, got %s", got)
	}
}

func TestCreateRejectsACurrentCode(t *testing.T) {
	d := validDraft()
	d.Code = 1002
	if _, err := testService(newFakeStore()).Create(context.Background(), 1, 8, d); !errors.Is(err, ErrExists) {
		t.Fatalf("expected ErrExists, got %v", err)
	}
}

func TestCreateAndReplaceRejectACodeUsedByAMembershipPlan(t *testing.T) {
	store := newFakeStore()
	store.planCodes = map[int]bool{9001: true}
	svc := testService(store)

	d := validDraft()
	d.Code = 9001
	if _, err := svc.Create(context.Background(), 1, 8, d); !errors.Is(err, ErrPlanCode) {
		t.Fatalf("create: expected ErrPlanCode, got %v", err)
	}
	store.current[8][9001] = Code{Code: 9001}
	if _, err := svc.Replace(context.Background(), 1, 8, 9001, validDraft()); !errors.Is(err, ErrPlanCode) {
		t.Fatalf("replace: expected ErrPlanCode, got %v", err)
	}
	if store.replaced != nil {
		t.Fatal("nothing may be written for a plan code")
	}
	// A code no plan uses keeps working.
	if _, err := svc.Replace(context.Background(), 1, 8, 1002, validDraft()); err != nil {
		t.Fatalf("replace of an ordinary code: %v", err)
	}
}
