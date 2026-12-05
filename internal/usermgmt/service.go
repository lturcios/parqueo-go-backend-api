// Package usermgmt holds the rules for who may use the web panel and how admins
// manage the users (parkusuarios) of their institution.
//
// The same table holds the Android operators: the email is the primary key and
// parkmovimientos references it, so users are never deleted or renamed. A user
// leaves by being disabled (active=false).
package usermgmt

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

// Roles stored in parkusuarios.rol.
const (
	RoleAdmin      = "admin"      // whole panel plus users and rates
	RoleSupervisor = "supervisor" // query panel, rate change, annulments and reports
	RoleOperator   = "operador"   // Android app only, no web access
)

const (
	maxEmailLength    = 120 // parkusuarios.email varchar(120)
	maxNameLength     = 120 // parkusuarios.nombre varchar(120)
	minPasswordLength = 8
	maxPasswordBytes  = 72 // bcrypt ignores anything longer
)

var (
	ErrNotFound      = errors.New("user not found")
	ErrDuplicate     = errors.New("a user with this email already exists")
	ErrSelfChange    = errors.New("you cannot change your own role or status")
	ErrSelfReset     = errors.New("use your own password change to set your password")
	ErrLastAdmin     = errors.New("at least one active admin is required")
	ErrWrongPassword = errors.New("the current password is incorrect")
	ErrLocation      = errors.New("the location does not belong to your institution")
)

// ValidationError reports invalid input; its message is safe to show to the user.
type ValidationError struct{ msg string }

func (e ValidationError) Error() string { return e.msg }

func invalid(msg string) error { return ValidationError{msg: msg} }

// Account is a stored user.
type Account struct {
	Email         string
	Name          string
	Role          string
	Active        bool
	InstitutionID int16
	LocationID    uint
	LocationName  string
	LastTime      time.Time
	PasswordHash  string
}

// CanUseWeb reports whether an account may sign in to and use the web panel.
func CanUseWeb(role string, active bool) bool {
	return active && (role == RoleAdmin || role == RoleSupervisor)
}

func validRole(role string) bool {
	return role == RoleAdmin || role == RoleSupervisor || role == RoleOperator
}

// Location is a parking location an admin can assign.
type Location struct {
	ID          uint
	Description string
}

// Store reads and writes parkusuarios.
type Store interface {
	// Get returns the account with this email, or ErrNotFound.
	Get(ctx context.Context, email string) (Account, error)
	// List returns the accounts of an institution.
	List(ctx context.Context, institutionID int16) ([]Account, error)
	// Locations returns the locations of an institution.
	Locations(ctx context.Context, institutionID int16) ([]Location, error)
	// Create stores a new account, or returns ErrDuplicate when the email exists.
	Create(ctx context.Context, account Account) error
	// Update locks the institution's active admins and the account in one transaction,
	// calls apply with the account and the number of active admins, and stores the
	// name, location, role and active flag it returns. It returns ErrNotFound when the
	// account does not belong to the institution, and any error apply returns.
	Update(ctx context.Context, institutionID int16, email string, apply func(current Account, activeAdmins int) (Account, error)) error
	// SetPassword stores a new bcrypt hash, or returns ErrNotFound.
	SetPassword(ctx context.Context, email, hash string) error
}

// Service applies the user management rules.
type Service struct {
	store Store
	cost  int // bcrypt cost
}

func NewService(store Store) *Service {
	return &Service{store: store, cost: bcrypt.DefaultCost}
}

// Account returns the stored account for an email; the auth middleware uses it on every request.
func (s *Service) Account(ctx context.Context, email string) (Account, error) {
	return s.store.Get(ctx, email)
}

// List returns the users of the admin's institution.
func (s *Service) List(ctx context.Context, admin Account) ([]Account, error) {
	return s.store.List(ctx, admin.InstitutionID)
}

// Locations returns the locations the admin can assign.
func (s *Service) Locations(ctx context.Context, admin Account) ([]Location, error) {
	return s.store.Locations(ctx, admin.InstitutionID)
}

// NewUser is the input to create a user.
type NewUser struct {
	Email      string
	Name       string
	Password   string
	Role       string
	LocationID uint
}

// Create adds an active user to the admin's institution.
func (s *Service) Create(ctx context.Context, admin Account, in NewUser) (Account, error) {
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return Account{}, err
	}
	name, err := normalizeName(in.Name)
	if err != nil {
		return Account{}, err
	}
	if !validRole(in.Role) {
		return Account{}, invalid("role must be admin, supervisor or operador")
	}
	if err := validatePassword(in.Password); err != nil {
		return Account{}, err
	}
	locationName, err := s.institutionLocation(ctx, admin.InstitutionID, in.LocationID)
	if err != nil {
		return Account{}, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), s.cost)
	if err != nil {
		return Account{}, err
	}
	account := Account{
		Email:         email,
		Name:          name,
		Role:          in.Role,
		Active:        true,
		InstitutionID: admin.InstitutionID,
		LocationID:    in.LocationID,
		PasswordHash:  string(hash),
	}
	if err := s.store.Create(ctx, account); err != nil {
		return Account{}, err
	}
	account.LocationName = locationName
	account.PasswordHash = ""
	return account, nil
}

// Changes lists the fields to update; nil fields stay unchanged.
type Changes struct {
	Name       *string
	LocationID *uint
	Role       *string
	Active     *bool
}

// Update edits a user of the admin's institution.
func (s *Service) Update(ctx context.Context, admin Account, email string, ch Changes) (Account, error) {
	if ch.Name == nil && ch.LocationID == nil && ch.Role == nil && ch.Active == nil {
		return Account{}, invalid("nothing to update")
	}
	var name string
	if ch.Name != nil {
		n, err := normalizeName(*ch.Name)
		if err != nil {
			return Account{}, err
		}
		name = n
	}
	if ch.Role != nil && !validRole(*ch.Role) {
		return Account{}, invalid("role must be admin, supervisor or operador")
	}
	var locationName string
	if ch.LocationID != nil {
		ln, err := s.institutionLocation(ctx, admin.InstitutionID, *ch.LocationID)
		if err != nil {
			return Account{}, err
		}
		locationName = ln
	}

	var updated Account
	err := s.store.Update(ctx, admin.InstitutionID, email, func(current Account, activeAdmins int) (Account, error) {
		next := current
		if ch.Name != nil {
			next.Name = name
		}
		if ch.LocationID != nil {
			next.LocationID = *ch.LocationID
			next.LocationName = locationName
		}
		if ch.Role != nil {
			next.Role = *ch.Role
		}
		if ch.Active != nil {
			next.Active = *ch.Active
		}
		self := strings.EqualFold(current.Email, admin.Email)
		if self && (next.Role != current.Role || next.Active != current.Active) {
			return Account{}, ErrSelfChange
		}
		wasAdmin := current.Active && current.Role == RoleAdmin
		staysAdmin := next.Active && next.Role == RoleAdmin
		if wasAdmin && !staysAdmin && activeAdmins <= 1 {
			return Account{}, ErrLastAdmin
		}
		updated = next
		return next, nil
	})
	if err != nil {
		return Account{}, err
	}
	updated.PasswordHash = ""
	return updated, nil
}

// ResetPassword sets a new password on another user of the admin's institution.
func (s *Service) ResetPassword(ctx context.Context, admin Account, email, password string) error {
	if strings.EqualFold(strings.TrimSpace(email), admin.Email) {
		return ErrSelfReset
	}
	if err := validatePassword(password); err != nil {
		return err
	}
	target, err := s.store.Get(ctx, email)
	if err != nil {
		return err
	}
	if target.InstitutionID != admin.InstitutionID {
		return ErrNotFound
	}
	// The database collation ignores case and accents, so the row found may be the
	// admin's own even when the request email differs: check the stored email too.
	if strings.EqualFold(target.Email, admin.Email) {
		return ErrSelfReset
	}
	return s.setPassword(ctx, target.Email, password)
}

// ChangeOwnPassword lets a web user replace their password after proving the current one.
func (s *Service) ChangeOwnPassword(ctx context.Context, user Account, current, next string) error {
	if err := validatePassword(next); err != nil {
		return err
	}
	stored, err := s.store.Get(ctx, user.Email)
	if err != nil {
		return err
	}
	if bcrypt.CompareHashAndPassword([]byte(stored.PasswordHash), []byte(current)) != nil {
		return ErrWrongPassword
	}
	return s.setPassword(ctx, stored.Email, next)
}

func (s *Service) setPassword(ctx context.Context, email, password string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.cost)
	if err != nil {
		return err
	}
	return s.store.SetPassword(ctx, email, string(hash))
}

func (s *Service) institutionLocation(ctx context.Context, institutionID int16, locationID uint) (string, error) {
	if locationID == 0 {
		return "", invalid("location is required")
	}
	locations, err := s.store.Locations(ctx, institutionID)
	if err != nil {
		return "", err
	}
	for _, l := range locations {
		if l.ID == locationID {
			return l.Description, nil
		}
	}
	return "", ErrLocation
}

func normalizeEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	if email == "" {
		return "", invalid("email is required")
	}
	if len(email) > maxEmailLength {
		return "", invalid("email must have at most 120 characters")
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return "", invalid("email is not valid")
	}
	return email, nil
}

func normalizeName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", invalid("name is required")
	}
	if utf8.RuneCountInString(name) > maxNameLength {
		return "", invalid("name must have at most 120 characters")
	}
	// parkusuarios.nombre is latin1: characters outside it would be stored as '?'.
	for _, r := range name {
		if r > 0xFF {
			return "", invalid("name contains unsupported characters")
		}
	}
	return name, nil
}

func validatePassword(password string) error {
	if utf8.RuneCountInString(password) < minPasswordLength {
		return invalid("password must have at least 8 characters")
	}
	if len(password) > maxPasswordBytes {
		return invalid("password must have at most 72 bytes")
	}
	return nil
}
