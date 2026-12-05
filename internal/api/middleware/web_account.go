package middleware

import (
	"context"
	"errors"
	"log"

	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v4"
	"github.com/parqueo/api/internal/usermgmt"
)

// accountKey is the fiber.Ctx local holding the signed-in usermgmt.Account.
const accountKey = "account"

// AccountLookup returns the stored account for an email.
type AccountLookup func(ctx context.Context, email string) (usermgmt.Account, error)

// WebAccount runs after AuthMiddleware. It reloads the user on every request, so a
// disabled user or a role change takes effect immediately instead of when the token
// expires, and rejects accounts without web access with 401 so the web signs them out.
func WebAccount(lookup AccountLookup) fiber.Handler {
	return func(c *fiber.Ctx) error {
		token, ok := c.Locals("user").(*jwt.Token)
		if !ok {
			return unauthorized(c)
		}
		claims, ok := token.Claims.(jwt.MapClaims)
		if !ok {
			return unauthorized(c)
		}
		email, _ := claims["email"].(string)
		if email == "" {
			return unauthorized(c)
		}
		account, err := lookup(c.UserContext(), email)
		if errors.Is(err, usermgmt.ErrNotFound) {
			return unauthorized(c)
		}
		if err != nil {
			log.Printf("auth: account lookup failed: %v", err)
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Internal server error"})
		}
		if !usermgmt.CanUseWeb(account.Role, account.Active) {
			return unauthorized(c)
		}
		account.PasswordHash = ""
		c.Locals(accountKey, account)
		return c.Next()
	}
}

// RequireRole lets only the given roles through; it must run after WebAccount.
func RequireRole(roles ...string) fiber.Handler {
	return func(c *fiber.Ctx) error {
		account, ok := CurrentAccount(c)
		if ok {
			for _, role := range roles {
				if account.Role == role {
					return c.Next()
				}
			}
		}
		return c.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "Forbidden"})
	}
}

// CurrentAccount returns the account WebAccount stored for this request.
func CurrentAccount(c *fiber.Ctx) (usermgmt.Account, bool) {
	account, ok := c.Locals(accountKey).(usermgmt.Account)
	return account, ok
}

func unauthorized(c *fiber.Ctx) error {
	return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{"error": "Unauthorized"})
}
