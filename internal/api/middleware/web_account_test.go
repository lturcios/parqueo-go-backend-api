package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v4"
	"github.com/parqueo/api/internal/usermgmt"
)

func accountApp(claims jwt.MapClaims, lookup AccountLookup) *fiber.App {
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		token := jwt.New(jwt.SigningMethodHS256)
		token.Claims = claims
		c.Locals("user", token)
		return c.Next()
	})
	app.Use(WebAccount(lookup))
	app.Get("/any", func(c *fiber.Ctx) error {
		a, _ := CurrentAccount(c)
		return c.JSON(fiber.Map{"email": a.Email, "hash": a.PasswordHash})
	})
	app.Get("/admin", RequireRole(usermgmt.RoleAdmin), func(c *fiber.Ctx) error {
		return c.JSON(fiber.Map{"ok": true})
	})
	return app
}

func call(t *testing.T, app *fiber.App, path string) (int, map[string]any) {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest("GET", path, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, payload
}

func lookupReturning(a usermgmt.Account, err error) AccountLookup {
	return func(ctx context.Context, email string) (usermgmt.Account, error) {
		if err != nil {
			return usermgmt.Account{}, err
		}
		a.Email = email
		return a, nil
	}
}

func TestWebAccountLetsActiveWebRolesThroughWithoutTheHash(t *testing.T) {
	for _, role := range []string{usermgmt.RoleAdmin, usermgmt.RoleSupervisor} {
		app := accountApp(jwt.MapClaims{"email": "a@example.com"}, lookupReturning(usermgmt.Account{Role: role, Active: true, PasswordHash: "$2a$secret"}, nil))
		status, payload := call(t, app, "/any")
		if status != 200 || payload["email"] != "a@example.com" || payload["hash"] != "" {
			t.Fatalf("%s: expected 200 without hash, got %d %v", role, status, payload)
		}
	}
}

func TestWebAccountRejectsAccountsWithoutWebAccess(t *testing.T) {
	cases := map[string]AccountLookup{
		"disabled admin": lookupReturning(usermgmt.Account{Role: usermgmt.RoleAdmin, Active: false}, nil),
		"operator":       lookupReturning(usermgmt.Account{Role: usermgmt.RoleOperator, Active: true}, nil),
		"deleted user":   lookupReturning(usermgmt.Account{}, usermgmt.ErrNotFound),
	}
	for name, lookup := range cases {
		status, payload := call(t, accountApp(jwt.MapClaims{"email": "a@example.com"}, lookup), "/any")
		if status != 401 || payload["error"] != "Unauthorized" {
			t.Fatalf("%s: expected 401 Unauthorized, got %d %v", name, status, payload)
		}
	}
}

func TestWebAccountRejectsTokenWithoutEmail(t *testing.T) {
	status, _ := call(t, accountApp(jwt.MapClaims{"ubicacion_id": float64(1)}, lookupReturning(usermgmt.Account{Role: usermgmt.RoleAdmin, Active: true}, nil)), "/any")
	if status != 401 {
		t.Fatalf("expected 401, got %d", status)
	}
}

func TestWebAccountReportsLookupFailureAsServerError(t *testing.T) {
	status, payload := call(t, accountApp(jwt.MapClaims{"email": "a@example.com"}, lookupReturning(usermgmt.Account{}, errors.New("dial tcp: refused"))), "/any")
	if status != 500 || payload["error"] != "Internal server error" {
		t.Fatalf("expected 500 without details, got %d %v", status, payload)
	}
}

func TestRequireRoleForbidsSupervisorsOnAdminRoutes(t *testing.T) {
	sup := accountApp(jwt.MapClaims{"email": "s@example.com"}, lookupReturning(usermgmt.Account{Role: usermgmt.RoleSupervisor, Active: true}, nil))
	if status, payload := call(t, sup, "/admin"); status != 403 || payload["error"] != "Forbidden" {
		t.Fatalf("expected 403 Forbidden, got %d %v", status, payload)
	}
	adm := accountApp(jwt.MapClaims{"email": "a@example.com"}, lookupReturning(usermgmt.Account{Role: usermgmt.RoleAdmin, Active: true}, nil))
	if status, _ := call(t, adm, "/admin"); status != 200 {
		t.Fatalf("expected 200 for admin, got %d", status)
	}
}
