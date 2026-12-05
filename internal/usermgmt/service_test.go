package usermgmt

import (
	"context"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// fakeStore keeps accounts in memory and mimics the Store contract.
type fakeStore struct {
	accounts  map[string]Account
	locations map[int16][]Location
}

func newFakeStore(accounts ...Account) *fakeStore {
	s := &fakeStore{
		accounts: map[string]Account{},
		locations: map[int16][]Location{
			1: {{ID: 8, Description: "Centro"}, {ID: 9, Description: "Mercado"}},
			2: {{ID: 20, Description: "Otra institución"}},
		},
	}
	for _, a := range accounts {
		s.accounts[strings.ToLower(a.Email)] = a
	}
	return s
}

func (s *fakeStore) Get(ctx context.Context, email string) (Account, error) {
	a, ok := s.accounts[strings.ToLower(strings.TrimSpace(email))]
	if !ok {
		return Account{}, ErrNotFound
	}
	return a, nil
}

func (s *fakeStore) List(ctx context.Context, institutionID int16) ([]Account, error) {
	var out []Account
	for _, a := range s.accounts {
		if a.InstitutionID == institutionID {
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *fakeStore) Locations(ctx context.Context, institutionID int16) ([]Location, error) {
	return s.locations[institutionID], nil
}

func (s *fakeStore) Create(ctx context.Context, account Account) error {
	if _, ok := s.accounts[account.Email]; ok {
		return ErrDuplicate
	}
	s.accounts[account.Email] = account
	return nil
}

func (s *fakeStore) Update(ctx context.Context, institutionID int16, email string, apply func(Account, int) (Account, error)) error {
	current, ok := s.accounts[strings.ToLower(email)]
	if !ok || current.InstitutionID != institutionID {
		return ErrNotFound
	}
	admins := 0
	for _, a := range s.accounts {
		if a.InstitutionID == institutionID && a.Active && a.Role == RoleAdmin {
			admins++
		}
	}
	next, err := apply(current, admins)
	if err != nil {
		return err
	}
	s.accounts[strings.ToLower(email)] = next
	return nil
}

func (s *fakeStore) SetPassword(ctx context.Context, email, hash string) error {
	a, ok := s.accounts[strings.ToLower(email)]
	if !ok {
		return ErrNotFound
	}
	a.PasswordHash = hash
	s.accounts[strings.ToLower(email)] = a
	return nil
}

func hashOf(t *testing.T, password string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

var (
	admin      = Account{Email: "admin@example.com", Name: "Admin", Role: RoleAdmin, Active: true, InstitutionID: 1, LocationID: 8}
	supervisor = Account{Email: "super@example.com", Name: "Super", Role: RoleSupervisor, Active: true, InstitutionID: 1, LocationID: 8}
	outsider   = Account{Email: "other@example.com", Name: "Other", Role: RoleOperator, Active: true, InstitutionID: 2, LocationID: 20}
)

func newTestService(store Store) *Service {
	return &Service{store: store, cost: bcrypt.MinCost}
}

func ptr[T any](v T) *T { return &v }

func TestCanUseWebOnlyForActiveAdminsAndSupervisors(t *testing.T) {
	cases := []struct {
		role   string
		active bool
		want   bool
	}{
		{RoleAdmin, true, true},
		{RoleSupervisor, true, true},
		{RoleOperator, true, false},
		{RoleAdmin, false, false},
		{RoleSupervisor, false, false},
		{"", true, false},
	}
	for _, c := range cases {
		if got := CanUseWeb(c.role, c.active); got != c.want {
			t.Errorf("CanUseWeb(%q, %v) = %v, want %v", c.role, c.active, got, c.want)
		}
	}
}

func TestCreateStoresActiveUserWithBcryptHashInAdminsInstitution(t *testing.T) {
	store := newFakeStore(admin)
	svc := newTestService(store)

	got, err := svc.Create(context.Background(), admin, NewUser{
		Email: "  New.User@Example.com ", Name: " María Pérez ", Password: "secret123", Role: RoleOperator, LocationID: 9,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got.Email != "new.user@example.com" || got.Name != "María Pérez" || got.LocationName != "Mercado" || got.PasswordHash != "" {
		t.Fatalf("unexpected result %+v", got)
	}
	stored := store.accounts["new.user@example.com"]
	if !stored.Active || stored.Role != RoleOperator || stored.InstitutionID != 1 || stored.LocationID != 9 {
		t.Fatalf("unexpected stored account %+v", stored)
	}
	if bcrypt.CompareHashAndPassword([]byte(stored.PasswordHash), []byte("secret123")) != nil {
		t.Fatal("stored password is not a bcrypt hash of the given password")
	}
}

func TestCreateRejectsInvalidInput(t *testing.T) {
	valid := NewUser{Email: "a@example.com", Name: "A", Password: "secret123", Role: RoleSupervisor, LocationID: 8}
	cases := map[string]func(*NewUser){
		"missing email":      func(u *NewUser) { u.Email = " " },
		"bad email":          func(u *NewUser) { u.Email = "not-an-email" },
		"display-name email": func(u *NewUser) { u.Email = "A <a@example.com>" },
		"long email":         func(u *NewUser) { u.Email = strings.Repeat("a", 110) + "@example.com" },
		"missing name":       func(u *NewUser) { u.Name = "  " },
		"long name":          func(u *NewUser) { u.Name = strings.Repeat("n", 121) },
		"non latin1 name":    func(u *NewUser) { u.Name = "Ana 😀" },
		"unknown role":       func(u *NewUser) { u.Role = "root" },
		"short password":     func(u *NewUser) { u.Password = "1234567" },
		"long password":      func(u *NewUser) { u.Password = strings.Repeat("p", 73) },
		"missing location":   func(u *NewUser) { u.LocationID = 0 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			store := newFakeStore(admin)
			in := valid
			mutate(&in)
			_, err := newTestService(store).Create(context.Background(), admin, in)
			var verr ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("expected a validation error, got %v", err)
			}
			if len(store.accounts) != 1 {
				t.Fatal("nothing must be stored on invalid input")
			}
		})
	}
}

func TestCreateRejectsLocationOfAnotherInstitution(t *testing.T) {
	_, err := newTestService(newFakeStore(admin)).Create(context.Background(), admin, NewUser{
		Email: "a@example.com", Name: "A", Password: "secret123", Role: RoleOperator, LocationID: 20,
	})
	if !errors.Is(err, ErrLocation) {
		t.Fatalf("expected ErrLocation, got %v", err)
	}
}

func TestCreateRejectsDuplicateEmail(t *testing.T) {
	_, err := newTestService(newFakeStore(admin, supervisor)).Create(context.Background(), admin, NewUser{
		Email: "SUPER@example.com", Name: "B", Password: "secret123", Role: RoleOperator, LocationID: 8,
	})
	if !errors.Is(err, ErrDuplicate) {
		t.Fatalf("expected ErrDuplicate, got %v", err)
	}
}

func TestUpdateChangesOnlyGivenFields(t *testing.T) {
	store := newFakeStore(admin, supervisor)

	got, err := newTestService(store).Update(context.Background(), admin, supervisor.Email, Changes{LocationID: ptr(uint(9)), Active: ptr(false)})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	stored := store.accounts[supervisor.Email]
	if stored.Active || stored.LocationID != 9 || stored.Name != "Super" || stored.Role != RoleSupervisor {
		t.Fatalf("unexpected stored account %+v", stored)
	}
	if got.LocationName != "Mercado" || got.Active {
		t.Fatalf("unexpected result %+v", got)
	}
}

func TestUpdateRejectsEmptyChanges(t *testing.T) {
	_, err := newTestService(newFakeStore(admin, supervisor)).Update(context.Background(), admin, supervisor.Email, Changes{})
	var verr ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("expected a validation error, got %v", err)
	}
}

func TestUpdateHidesUsersOfAnotherInstitution(t *testing.T) {
	store := newFakeStore(admin, outsider)

	_, err := newTestService(store).Update(context.Background(), admin, outsider.Email, Changes{Active: ptr(false)})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if !store.accounts[outsider.Email].Active {
		t.Fatal("the outsider must stay unchanged")
	}
}

func TestAdminCannotChangeOwnRoleOrStatus(t *testing.T) {
	for name, ch := range map[string]Changes{
		"role":   {Role: ptr(RoleSupervisor)},
		"status": {Active: ptr(false)},
	} {
		t.Run(name, func(t *testing.T) {
			second := Account{Email: "admin2@example.com", Role: RoleAdmin, Active: true, InstitutionID: 1, LocationID: 8}
			store := newFakeStore(admin, second)
			_, err := newTestService(store).Update(context.Background(), admin, "ADMIN@example.com", ch)
			if !errors.Is(err, ErrSelfChange) {
				t.Fatalf("expected ErrSelfChange, got %v", err)
			}
		})
	}
}

func TestAdminCanEditOwnNameAndLocation(t *testing.T) {
	store := newFakeStore(admin)

	_, err := newTestService(store).Update(context.Background(), admin, admin.Email, Changes{Name: ptr("Jefa"), LocationID: ptr(uint(9)), Role: ptr(RoleAdmin), Active: ptr(true)})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if got := store.accounts[admin.Email]; got.Name != "Jefa" || got.LocationID != 9 {
		t.Fatalf("unexpected stored account %+v", got)
	}
}

func TestUpdateKeepsAtLeastOneActiveAdmin(t *testing.T) {
	// The acting admin was demoted by someone else in the meantime: the store only sees one active admin.
	other := Account{Email: "admin2@example.com", Role: RoleAdmin, Active: true, InstitutionID: 1, LocationID: 8}
	store := newFakeStore(other)

	_, err := newTestService(store).Update(context.Background(), admin, other.Email, Changes{Role: ptr(RoleOperator)})
	if !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("expected ErrLastAdmin, got %v", err)
	}
	if store.accounts[other.Email].Role != RoleAdmin {
		t.Fatal("the last admin must stay unchanged")
	}
}

func TestUpdateCanDemoteAnAdminWhenAnotherRemains(t *testing.T) {
	other := Account{Email: "admin2@example.com", Role: RoleAdmin, Active: true, InstitutionID: 1, LocationID: 8}
	store := newFakeStore(admin, other)

	if _, err := newTestService(store).Update(context.Background(), admin, other.Email, Changes{Active: ptr(false)}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if store.accounts[other.Email].Active {
		t.Fatal("expected the second admin to be disabled")
	}
}

func TestResetPasswordStoresNewHash(t *testing.T) {
	target := supervisor
	target.PasswordHash = hashOf(t, "oldpassword")
	store := newFakeStore(admin, target)

	if err := newTestService(store).ResetPassword(context.Background(), admin, target.Email, "newpassword"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(store.accounts[target.Email].PasswordHash), []byte("newpassword")) != nil {
		t.Fatal("expected the new password to be stored as bcrypt")
	}
}

func TestResetPasswordRules(t *testing.T) {
	store := newFakeStore(admin, outsider)
	svc := newTestService(store)

	if err := svc.ResetPassword(context.Background(), admin, " Admin@example.com", "newpassword"); !errors.Is(err, ErrSelfReset) {
		t.Fatalf("self reset: expected ErrSelfReset, got %v", err)
	}
	if err := svc.ResetPassword(context.Background(), admin, outsider.Email, "newpassword"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other institution: expected ErrNotFound, got %v", err)
	}
	if err := svc.ResetPassword(context.Background(), admin, "missing@example.com", "newpassword"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing user: expected ErrNotFound, got %v", err)
	}
	var verr ValidationError
	if err := svc.ResetPassword(context.Background(), admin, outsider.Email, "short"); !errors.As(err, &verr) {
		t.Fatalf("short password: expected a validation error, got %v", err)
	}
	if store.accounts[outsider.Email].PasswordHash != "" {
		t.Fatal("no password must be stored when a rule fails")
	}
}

func TestChangeOwnPasswordRequiresCurrentPassword(t *testing.T) {
	user := supervisor
	user.PasswordHash = hashOf(t, "oldpassword")
	store := newFakeStore(user)
	svc := newTestService(store)

	if err := svc.ChangeOwnPassword(context.Background(), user, "wrong", "newpassword"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("expected ErrWrongPassword, got %v", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(store.accounts[user.Email].PasswordHash), []byte("oldpassword")) != nil {
		t.Fatal("a wrong current password must not change the stored hash")
	}

	if err := svc.ChangeOwnPassword(context.Background(), user, "oldpassword", "newpassword"); err != nil {
		t.Fatalf("change: %v", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(store.accounts[user.Email].PasswordHash), []byte("newpassword")) != nil {
		t.Fatal("expected the new password to be stored as bcrypt")
	}
}

// collationStore resolves accent-variant emails to the same row, like utf8mb4_unicode_ci.
type collationStore struct{ *fakeStore }

func (s collationStore) Get(ctx context.Context, email string) (Account, error) {
	return s.fakeStore.Get(ctx, strings.ReplaceAll(email, "á", "a"))
}

func TestResetPasswordRejectsOwnAccountResolvedByCollation(t *testing.T) {
	self := admin
	self.PasswordHash = hashOf(t, "adminpass1")
	store := newFakeStore(self)

	err := newTestService(collationStore{store}).ResetPassword(context.Background(), admin, "ádmin@example.com", "newpassword")
	if !errors.Is(err, ErrSelfReset) {
		t.Fatalf("expected ErrSelfReset, got %v", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(store.accounts[admin.Email].PasswordHash), []byte("adminpass1")) != nil {
		t.Fatal("the admin's password must stay unchanged")
	}
}
