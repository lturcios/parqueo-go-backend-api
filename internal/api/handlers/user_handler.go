package handlers

import (
	"errors"
	"log"
	"net/url"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/parqueo/api/internal/api/middleware"
	"github.com/parqueo/api/internal/usermgmt"
)

type userResponse struct {
	Email       string     `json:"email"`
	Nombre      string     `json:"nombre"`
	Rol         string     `json:"rol"`
	Activo      bool       `json:"activo"`
	UbicacionID uint       `json:"ubicacion_id"`
	Ubicacion   string     `json:"ubicacion"`
	LastTime    *time.Time `json:"last_time"`
}

func toUserResponse(a usermgmt.Account) userResponse {
	r := userResponse{
		Email:       a.Email,
		Nombre:      a.Name,
		Rol:         a.Role,
		Activo:      a.Active,
		UbicacionID: a.LocationID,
		Ubicacion:   a.LocationName,
	}
	if !a.LastTime.IsZero() {
		r.LastTime = &a.LastTime
	}
	return r
}

type createUserRequest struct {
	Email       string `json:"email"`
	Nombre      string `json:"nombre"`
	Password    string `json:"password"`
	Rol         string `json:"rol"`
	UbicacionID uint   `json:"ubicacion_id"`
}

type updateUserRequest struct {
	Nombre      *string `json:"nombre"`
	UbicacionID *uint   `json:"ubicacion_id"`
	Rol         *string `json:"rol"`
	Activo      *bool   `json:"activo"`
}

type resetPasswordRequest struct {
	Password string `json:"password"`
}

type changeOwnPasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// userError maps usermgmt errors to HTTP responses. A wrong current password is a 400,
// not a 401, because the web signs the user out on any 401.
func userError(c *fiber.Ctx, action string, err error) error {
	var verr usermgmt.ValidationError
	switch {
	case errors.As(err, &verr), errors.Is(err, usermgmt.ErrLocation), errors.Is(err, usermgmt.ErrWrongPassword):
		return c.Status(400).JSON(fiber.Map{"error": err.Error()})
	case errors.Is(err, usermgmt.ErrNotFound):
		return c.Status(404).JSON(fiber.Map{"error": err.Error()})
	case errors.Is(err, usermgmt.ErrDuplicate), errors.Is(err, usermgmt.ErrSelfChange),
		errors.Is(err, usermgmt.ErrSelfReset), errors.Is(err, usermgmt.ErrLastAdmin):
		return c.Status(409).JSON(fiber.Map{"error": err.Error()})
	default:
		log.Printf("users: %s failed: %v", action, err)
		return c.Status(500).JSON(fiber.Map{"error": "Internal server error"})
	}
}

func emailParam(c *fiber.Ctx) string {
	raw := c.Params("email")
	if email, err := url.PathUnescape(raw); err == nil {
		return email
	}
	return raw
}

// GetMe returns the signed-in user as stored now, so the web can refresh its role.
func GetMe(c *fiber.Ctx) error {
	account, _ := middleware.CurrentAccount(c)
	return c.JSON(fiber.Map{
		"email":          account.Email,
		"nombre":         account.Name,
		"rol":            account.Role,
		"ubicacion_id":   account.LocationID,
		"institucion_id": account.InstitutionID,
	})
}

// ChangeOwnPassword lets any web user replace their password.
func ChangeOwnPassword(svc *usermgmt.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		var req changeOwnPasswordRequest
		if err := c.BodyParser(&req); err != nil {
			return c.Status(400).JSON(fiber.Map{"error": "Cannot parse JSON"})
		}
		account, _ := middleware.CurrentAccount(c)
		if err := svc.ChangeOwnPassword(c.UserContext(), account, req.CurrentPassword, req.NewPassword); err != nil {
			return userError(c, "change own password", err)
		}
		return c.SendStatus(fiber.StatusNoContent)
	}
}

// ListUsers returns the users of the admin's institution.
func ListUsers(svc *usermgmt.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		admin, _ := middleware.CurrentAccount(c)
		accounts, err := svc.List(c.UserContext(), admin)
		if err != nil {
			return userError(c, "list", err)
		}
		users := make([]userResponse, len(accounts))
		for i, a := range accounts {
			users[i] = toUserResponse(a)
		}
		return c.JSON(users)
	}
}

// ListLocations returns the locations an admin can assign to users.
func ListLocations(svc *usermgmt.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		admin, _ := middleware.CurrentAccount(c)
		locations, err := svc.Locations(c.UserContext(), admin)
		if err != nil {
			return userError(c, "list locations", err)
		}
		out := make([]fiber.Map, len(locations))
		for i, l := range locations {
			out[i] = fiber.Map{"id": l.ID, "descripcion": l.Description}
		}
		return c.JSON(out)
	}
}

// CreateUser adds an active user to the admin's institution.
func CreateUser(svc *usermgmt.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		var req createUserRequest
		if err := c.BodyParser(&req); err != nil {
			return c.Status(400).JSON(fiber.Map{"error": "Cannot parse JSON"})
		}
		admin, _ := middleware.CurrentAccount(c)
		account, err := svc.Create(c.UserContext(), admin, usermgmt.NewUser{
			Email:      req.Email,
			Name:       req.Nombre,
			Password:   req.Password,
			Role:       req.Rol,
			LocationID: req.UbicacionID,
		})
		if err != nil {
			return userError(c, "create", err)
		}
		return c.Status(fiber.StatusCreated).JSON(toUserResponse(account))
	}
}

// UpdateUser edits name, location, role or active flag of a user.
func UpdateUser(svc *usermgmt.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		var req updateUserRequest
		if err := c.BodyParser(&req); err != nil {
			return c.Status(400).JSON(fiber.Map{"error": "Cannot parse JSON"})
		}
		admin, _ := middleware.CurrentAccount(c)
		account, err := svc.Update(c.UserContext(), admin, emailParam(c), usermgmt.Changes{
			Name:       req.Nombre,
			LocationID: req.UbicacionID,
			Role:       req.Rol,
			Active:     req.Activo,
		})
		if err != nil {
			return userError(c, "update", err)
		}
		return c.JSON(toUserResponse(account))
	}
}

// ResetUserPassword sets a new password on another user.
func ResetUserPassword(svc *usermgmt.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		var req resetPasswordRequest
		if err := c.BodyParser(&req); err != nil {
			return c.Status(400).JSON(fiber.Map{"error": "Cannot parse JSON"})
		}
		admin, _ := middleware.CurrentAccount(c)
		if err := svc.ResetPassword(c.UserContext(), admin, emailParam(c), req.Password); err != nil {
			return userError(c, "reset password", err)
		}
		return c.SendStatus(fiber.StatusNoContent)
	}
}

// RegisterUserRoutes mounts the user routes on a router already protected by
// AuthMiddleware and WebAccount. Every web user can read themselves and change their
// own password; only admins manage users.
func RegisterUserRoutes(api fiber.Router, svc *usermgmt.Service) {
	api.Get("/me", GetMe)
	api.Put("/me/password", ChangeOwnPassword(svc))

	adminOnly := middleware.RequireRole(usermgmt.RoleAdmin)
	api.Get("/locations", adminOnly, ListLocations(svc))
	api.Get("/users", adminOnly, ListUsers(svc))
	api.Post("/users", adminOnly, CreateUser(svc))
	api.Patch("/users/:email", adminOnly, UpdateUser(svc))
	api.Put("/users/:email/password", adminOnly, ResetUserPassword(svc))
}
