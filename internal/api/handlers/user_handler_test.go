package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v4"
	"github.com/parqueo/api/internal/api/middleware"
	"github.com/parqueo/api/internal/usermgmt"
	"golang.org/x/crypto/bcrypt"
)

// memoryUsers is an in-memory usermgmt.Store for the HTTP tests.
type memoryUsers struct{ accounts map[string]usermgmt.Account }

func (m *memoryUsers) Get(ctx context.Context, email string) (usermgmt.Account, error) {
	a, ok := m.accounts[strings.ToLower(email)]
	if !ok {
		return usermgmt.Account{}, usermgmt.ErrNotFound
	}
	return a, nil
}

func (m *memoryUsers) List(ctx context.Context, institutionID int16) ([]usermgmt.Account, error) {
	var out []usermgmt.Account
	for _, a := range m.accounts {
		if a.InstitutionID == institutionID {
			out = append(out, a)
		}
	}
	return out, nil
}

func (m *memoryUsers) Locations(ctx context.Context, institutionID int16) ([]usermgmt.Location, error) {
	if institutionID != 1 {
		return nil, nil
	}
	return []usermgmt.Location{{ID: 8, Description: "Centro"}}, nil
}

func (m *memoryUsers) Create(ctx context.Context, a usermgmt.Account) error {
	if _, ok := m.accounts[a.Email]; ok {
		return usermgmt.ErrDuplicate
	}
	m.accounts[a.Email] = a
	return nil
}

func (m *memoryUsers) Update(ctx context.Context, institutionID int16, email string, apply func(usermgmt.Account, int) (usermgmt.Account, error)) error {
	current, ok := m.accounts[strings.ToLower(email)]
	if !ok || current.InstitutionID != institutionID {
		return usermgmt.ErrNotFound
	}
	admins := 0
	for _, a := range m.accounts {
		if a.InstitutionID == institutionID && a.Active && a.Role == usermgmt.RoleAdmin {
			admins++
		}
	}
	next, err := apply(current, admins)
	if err != nil {
		return err
	}
	m.accounts[current.Email] = next
	return nil
}

func (m *memoryUsers) SetPassword(ctx context.Context, email, hash string) error {
	a, ok := m.accounts[strings.ToLower(email)]
	if !ok {
		return usermgmt.ErrNotFound
	}
	a.PasswordHash = hash
	m.accounts[a.Email] = a
	return nil
}

func hashFor(t *testing.T, password string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

func newMemoryUsers(t *testing.T) *memoryUsers {
	return &memoryUsers{accounts: map[string]usermgmt.Account{
		"admin@example.com": {Email: "admin@example.com", Name: "Admin", Role: usermgmt.RoleAdmin, Active: true, InstitutionID: 1, LocationID: 8, PasswordHash: hashFor(t, "adminpass1")},
		"super@example.com": {Email: "super@example.com", Name: "Super", Role: usermgmt.RoleSupervisor, Active: true, InstitutionID: 1, LocationID: 8, PasswordHash: hashFor(t, "superpass1")},
		"far@example.com":   {Email: "far@example.com", Name: "Far", Role: usermgmt.RoleOperator, Active: true, InstitutionID: 2, LocationID: 20},
	}}
}

// usersApp signs every request in as `as`, through the real WebAccount middleware.
func usersApp(store *memoryUsers, as string) *fiber.App {
	svc := usermgmt.NewService(store)
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("user", tokenFor(as))
		return c.Next()
	})
	app.Use(middleware.WebAccount(svc.Account))
	RegisterUserRoutes(app, svc)
	return app
}

func TestSupervisorCannotUseAdminUserRoutes(t *testing.T) {
	app := usersApp(newMemoryUsers(t), "super@example.com")
	for _, r := range []struct{ method, path, body string }{
		{"GET", "/users", ""},
		{"GET", "/locations", ""},
		{"POST", "/users", `{"email":"x@example.com","nombre":"X","password":"secret123","rol":"admin","ubicacion_id":8}`},
		{"PATCH", "/users/super@example.com", `{"rol":"admin"}`},
		{"PUT", "/users/admin@example.com/password", `{"password":"hijacked1"}`},
	} {
		status, payload := send(t, app, r.method, r.path, r.body)
		if status != 403 || payload["error"] != "Forbidden" {
			t.Fatalf("%s %s: expected 403, got %d %v", r.method, r.path, status, payload)
		}
	}
}

func TestMeReturnsTheStoredRole(t *testing.T) {
	status, payload := send(t, usersApp(newMemoryUsers(t), "super@example.com"), "GET", "/me", "")
	if status != 200 || payload["rol"] != "supervisor" || payload["email"] != "super@example.com" {
		t.Fatalf("unexpected response %d %v", status, payload)
	}
}

func TestCreateUserReturns201WithoutPassword(t *testing.T) {
	store := newMemoryUsers(t)
	status, payload := send(t, usersApp(store, "admin@example.com"), "POST", "/users",
		`{"email":"new@example.com","nombre":"Nuevo","password":"secret123","rol":"operador","ubicacion_id":8}`)

	if status != 201 {
		t.Fatalf("expected 201, got %d %v", status, payload)
	}
	if payload["email"] != "new@example.com" || payload["rol"] != "operador" || payload["activo"] != true || payload["ubicacion"] != "Centro" {
		t.Fatalf("unexpected body %v", payload)
	}
	for _, key := range []string{"password", "PasswordHash", "password_hash"} {
		if _, ok := payload[key]; ok {
			t.Fatalf("the response must not include %q", key)
		}
	}
	if _, ok := store.accounts["new@example.com"]; !ok {
		t.Fatal("expected the user to be stored")
	}
}

func TestUserRoutesMapRuleErrorsToStatusCodes(t *testing.T) {
	cases := []struct {
		name, method, path, body string
		status                   int
	}{
		{"invalid input", "POST", "/users", `{"email":"bad","nombre":"X","password":"secret123","rol":"operador","ubicacion_id":8}`, 400},
		{"duplicate", "POST", "/users", `{"email":"super@example.com","nombre":"X","password":"secret123","rol":"operador","ubicacion_id":8}`, 409},
		{"foreign location", "POST", "/users", `{"email":"y@example.com","nombre":"X","password":"secret123","rol":"operador","ubicacion_id":20}`, 400},
		{"self change", "PATCH", "/users/admin@example.com", `{"activo":false}`, 409},
		{"other institution", "PATCH", "/users/far@example.com", `{"activo":false}`, 404},
		{"self reset", "PUT", "/users/admin@example.com/password", `{"password":"newpass123"}`, 409},
		{"unknown user", "PUT", "/users/nobody@example.com/password", `{"password":"newpass123"}`, 404},
		{"bad json", "PATCH", "/users/super@example.com", `{`, 400},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status, payload := send(t, usersApp(newMemoryUsers(t), "admin@example.com"), c.method, c.path, c.body)
			if status != c.status {
				t.Fatalf("expected %d, got %d %v", c.status, status, payload)
			}
			if msg, _ := payload["error"].(string); msg == "" {
				t.Fatalf("expected an error message, got %v", payload)
			}
		})
	}
}

func TestUpdateUserAcceptsAnEncodedEmail(t *testing.T) {
	store := newMemoryUsers(t)
	status, payload := send(t, usersApp(store, "admin@example.com"), "PATCH", "/users/super%40example.com", `{"activo":false}`)

	if status != 200 || payload["activo"] != false {
		t.Fatalf("expected 200 with activo=false, got %d %v", status, payload)
	}
	if store.accounts["super@example.com"].Active {
		t.Fatal("expected the supervisor to be disabled")
	}
}

func TestChangeOwnPasswordWrongCurrentIsNot401(t *testing.T) {
	store := newMemoryUsers(t)
	app := usersApp(store, "super@example.com")

	status, payload := send(t, app, "PUT", "/me/password", `{"current_password":"wrong","new_password":"newpass123"}`)
	if status != 400 || payload["error"] != usermgmt.ErrWrongPassword.Error() {
		t.Fatalf("expected 400 wrong password, got %d %v", status, payload)
	}

	status, _ = sendNoBody(t, app, "PUT", "/me/password", `{"current_password":"superpass1","new_password":"newpass123"}`)
	if status != 204 {
		t.Fatalf("expected 204, got %d", status)
	}
	if bcrypt.CompareHashAndPassword([]byte(store.accounts["super@example.com"].PasswordHash), []byte("newpass123")) != nil {
		t.Fatal("expected the new password to be stored")
	}
}

func TestDisabledUserIsSignedOutOnTheNextRequest(t *testing.T) {
	store := newMemoryUsers(t)
	if status, _ := send(t, usersApp(store, "admin@example.com"), "PATCH", "/users/super@example.com", `{"activo":false}`); status != 200 {
		t.Fatalf("disable: expected 200, got %d", status)
	}
	status, _ := send(t, usersApp(store, "super@example.com"), "GET", "/me", "")
	if status != 401 {
		t.Fatalf("expected the disabled user to get 401, got %d", status)
	}
}

func tokenFor(email string) *jwt.Token {
	token := jwt.New(jwt.SigningMethodHS256)
	token.Claims = jwt.MapClaims{"email": email, "ubicacion_id": float64(8)}
	return token
}

// sendNoBody is send for responses without a JSON body, such as 204.
func sendNoBody(t *testing.T, app *fiber.App, method, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// fullApp mirrors cmd/api/main.go: public /login, then the real JWT and WebAccount
// middlewares in front of every other route.
func fullApp(t *testing.T, store *memoryUsers) *fiber.App {
	t.Helper()
	t.Setenv("JWT_SECRET", "test-secret")
	svc := usermgmt.NewService(store)
	app := fiber.New()
	api := app.Group("/api")
	api.Post("/login", func(c *fiber.Ctx) error { return c.JSON(fiber.Map{"public": true}) })
	api.Use(middleware.AuthMiddleware(), middleware.WebAccount(svc.Account))
	RegisterUserRoutes(api, svc)
	api.Get("/rates", func(c *fiber.Ctx) error { return c.JSON(fiber.Map{"ok": true}) })
	return app
}

func signedToken(t *testing.T, email string) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"email": email, "ubicacion_id": float64(8), "exp": float64(4102444800)})
	signed, err := token.SignedString([]byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func callAs(t *testing.T, app *fiber.App, email, method, path, body string) int {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if email != "" {
		req.Header.Set("Authorization", "Bearer "+signedToken(t, email))
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestFullStackAuthorization(t *testing.T) {
	store := newMemoryUsers(t)
	store.accounts["op@example.com"] = usermgmt.Account{Email: "op@example.com", Role: usermgmt.RoleOperator, Active: true, InstitutionID: 1, LocationID: 8}
	store.accounts["admin2@example.com"] = usermgmt.Account{Email: "admin2@example.com", Role: usermgmt.RoleAdmin, Active: true, InstitutionID: 2, LocationID: 20}
	app := fullApp(t, store)

	cases := []struct {
		name, as, method, path, body string
		status                       int
	}{
		{"login stays public", "", "POST", "/api/login", `{}`, 200},
		{"no token", "", "GET", "/api/rates", "", 401},
		{"operator token", "op@example.com", "GET", "/api/rates", "", 401},
		{"unknown user", "ghost@example.com", "GET", "/api/rates", "", 401},
		{"supervisor reads rates", "super@example.com", "GET", "/api/rates", "", 200},
		{"supervisor lists users", "super@example.com", "GET", "/api/users", "", 403},
		{"supervisor lists locations", "super@example.com", "GET", "/api/locations", "", 403},
		{"foreign admin edits user", "admin2@example.com", "PATCH", "/api/users/super@example.com", `{"activo":false}`, 404},
		{"foreign admin resets password", "admin2@example.com", "PUT", "/api/users/super@example.com/password", `{"password":"newpass123"}`, 404},
		{"admin demotes self", "admin@example.com", "PATCH", "/api/users/admin@example.com", `{"rol":"supervisor"}`, 409},
		{"admin resets own password", "admin@example.com", "PUT", "/api/users/ADMIN@example.com/password", `{"password":"newpass123"}`, 409},
		{"admin assigns foreign location", "admin@example.com", "PATCH", "/api/users/super@example.com", `{"ubicacion_id":20}`, 400},
		{"admin disables supervisor", "admin@example.com", "PATCH", "/api/users/super@example.com", `{"activo":false}`, 200},
		{"disabled supervisor is signed out", "super@example.com", "GET", "/api/rates", "", 401},
	}
	for _, c := range cases {
		if got := callAs(t, app, c.as, c.method, c.path, c.body); got != c.status {
			t.Fatalf("%s: expected %d, got %d", c.name, c.status, got)
		}
	}
}

func httptestRequest(method, path, body string) *http.Request {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func decodeJSON(t *testing.T, r io.Reader, v any) {
	t.Helper()
	if err := json.NewDecoder(r).Decode(v); err != nil {
		t.Fatalf("decode response: %v", err)
	}
}
