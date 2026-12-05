package handlers

import (
	"errors"
	"log"
	"strconv"

	"github.com/gofiber/fiber/v2"
	"github.com/parqueo/api/internal/api/middleware"
	"github.com/parqueo/api/internal/rates"
	"github.com/parqueo/api/internal/usermgmt"
)

type tierJSON struct {
	TiempoMinimo   int     `json:"tiempo_minimo"`
	TiempoMaximo   int     `json:"tiempo_maximo"`
	PrecioUnitario float64 `json:"precio_unitario"`
}

type rateCodeResponse struct {
	CodigoPresup     int        `json:"codigo_presup"`
	Descripcion      string     `json:"descripcion"`
	Periodo          string     `json:"periodo"`
	TiempoTolerancia int        `json:"tiempo_tolerancia"`
	IconFile         *int       `json:"iconfile"`
	Tipo             string     `json:"tipo"` // "vehiculo" or "otro"
	Referencia       string     `json:"referencia"`
	Vigencia         string     `json:"vigencia"`
	Tramos           []tierJSON `json:"tramos"`
}

type rateDraftRequest struct {
	CodigoPresup     int        `json:"codigo_presup"`
	Descripcion      string     `json:"descripcion"`
	Periodo          string     `json:"periodo"`
	TiempoTolerancia int        `json:"tiempo_tolerancia"`
	IconFile         *int       `json:"iconfile"`
	Referencia       string     `json:"referencia"`
	Tramos           []tierJSON `json:"tramos"`
}

type ratePreviewRequest struct {
	Periodo          string     `json:"periodo"`
	TiempoTolerancia int        `json:"tiempo_tolerancia"`
	Tramos           []tierJSON `json:"tramos"`
	Minutos          []int      `json:"minutos"`
}

func toTiers(in []tierJSON) []rates.Tier {
	out := make([]rates.Tier, len(in))
	for i, t := range in {
		out[i] = rates.Tier{Min: t.TiempoMinimo, Max: t.TiempoMaximo, Price: t.PrecioUnitario}
	}
	return out
}

func fromTiers(in []rates.Tier) []tierJSON {
	out := make([]tierJSON, len(in))
	for i, t := range in {
		out[i] = tierJSON{TiempoMinimo: t.Min, TiempoMaximo: t.Max, PrecioUnitario: t.Price}
	}
	return out
}

func rateType(icon *int) string {
	if rates.IsOtherIncome(icon) {
		return "otro"
	}
	return "vehiculo"
}

func toRateCodeResponse(c rates.Code) rateCodeResponse {
	return rateCodeResponse{
		CodigoPresup:     c.Code,
		Descripcion:      c.Description,
		Periodo:          c.Period,
		TiempoTolerancia: c.Tolerance,
		IconFile:         c.IconFile,
		Tipo:             rateType(c.IconFile),
		Referencia:       c.Reference,
		Vigencia:         c.Vigencia.Format("2006-01-02"),
		Tramos:           fromTiers(c.Tiers),
	}
}

func draftResponse(d rates.Draft, vigencia string) rateCodeResponse {
	return toRateCodeResponse(rates.Code{
		Code: d.Code, Description: d.Description, Period: d.Period, Tolerance: d.Tolerance,
		IconFile: d.IconFile, Reference: d.Reference, Tiers: d.Tiers,
	}).withVigencia(vigencia)
}

func (r rateCodeResponse) withVigencia(v string) rateCodeResponse {
	r.Vigencia = v
	return r
}

func (r rateDraftRequest) draft() rates.Draft {
	return rates.Draft{
		Code: r.CodigoPresup, Description: r.Descripcion, Period: r.Periodo, Tolerance: r.TiempoTolerancia,
		IconFile: r.IconFile, Reference: r.Referencia, Tiers: toTiers(r.Tramos),
	}
}

// rateError maps rates errors to HTTP responses.
func rateError(c *fiber.Ctx, action string, err error) error {
	var verr rates.ValidationError
	switch {
	case errors.As(err, &verr), errors.Is(err, rates.ErrLocation):
		return c.Status(400).JSON(fiber.Map{"error": err.Error()})
	case errors.Is(err, rates.ErrNotFound):
		return c.Status(404).JSON(fiber.Map{"error": err.Error()})
	case errors.Is(err, rates.ErrExists), errors.Is(err, rates.ErrInUse), errors.Is(err, rates.ErrBusy), errors.Is(err, rates.ErrPlanCode):
		return c.Status(409).JSON(fiber.Map{"error": err.Error()})
	default:
		log.Printf("rates: %s failed: %v", action, err)
		return c.Status(500).JSON(fiber.Map{"error": "Internal server error"})
	}
}

// locationQuery reads the required ubicacion_id query parameter (0 when missing or invalid;
// the service rejects 0).
func locationQuery(c *fiber.Ctx) uint {
	id, err := strconv.ParseUint(c.Query("ubicacion_id"), 10, 32)
	if err != nil {
		return 0
	}
	return uint(id)
}

func codeParam(c *fiber.Ctx) (int, bool) {
	code, err := strconv.Atoi(c.Params("codigo"))
	return code, err == nil && code > 0
}

// ListRateCodes returns the current rate codes of a location.
func ListRateCodes(svc *rates.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		admin, _ := middleware.CurrentAccount(c)
		codes, err := svc.List(c.UserContext(), admin.InstitutionID, locationQuery(c))
		if err != nil {
			return rateError(c, "list", err)
		}
		out := make([]rateCodeResponse, len(codes))
		for i, code := range codes {
			out[i] = toRateCodeResponse(code)
		}
		return c.JSON(out)
	}
}

// CreateRateCode adds a new current rate code to a location.
func CreateRateCode(svc *rates.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		var req rateDraftRequest
		if err := c.BodyParser(&req); err != nil {
			return c.Status(400).JSON(fiber.Map{"error": "Cannot parse JSON"})
		}
		admin, _ := middleware.CurrentAccount(c)
		d, err := svc.Create(c.UserContext(), admin.InstitutionID, locationQuery(c), req.draft())
		if err != nil {
			return rateError(c, "create", err)
		}
		return c.Status(fiber.StatusCreated).JSON(draftResponse(d, svc.Today()))
	}
}

// ReplaceRateCode publishes a new version of a current rate code.
func ReplaceRateCode(svc *rates.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		code, ok := codeParam(c)
		if !ok {
			return c.Status(400).JSON(fiber.Map{"error": "codigo_presup must be a positive number"})
		}
		var req rateDraftRequest
		if err := c.BodyParser(&req); err != nil {
			return c.Status(400).JSON(fiber.Map{"error": "Cannot parse JSON"})
		}
		admin, _ := middleware.CurrentAccount(c)
		d, err := svc.Replace(c.UserContext(), admin.InstitutionID, locationQuery(c), code, req.draft())
		if err != nil {
			return rateError(c, "replace", err)
		}
		return c.JSON(draftResponse(d, svc.Today()))
	}
}

// DeactivateRateCode retires a current rate code.
func DeactivateRateCode(svc *rates.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		code, ok := codeParam(c)
		if !ok {
			return c.Status(400).JSON(fiber.Map{"error": "codigo_presup must be a positive number"})
		}
		admin, _ := middleware.CurrentAccount(c)
		if err := svc.Deactivate(c.UserContext(), admin.InstitutionID, locationQuery(c), code); err != nil {
			return rateError(c, "deactivate", err)
		}
		return c.SendStatus(fiber.StatusNoContent)
	}
}

// PreviewRate returns what typical stays would cost with the given rules.
func PreviewRate(c *fiber.Ctx) error {
	var req ratePreviewRequest
	if err := c.BodyParser(&req); err != nil {
		return c.Status(400).JSON(fiber.Map{"error": "Cannot parse JSON"})
	}
	examples, err := rates.Preview(req.Periodo, req.TiempoTolerancia, toTiers(req.Tramos), req.Minutos)
	if err != nil {
		return rateError(c, "preview", err)
	}
	out := make([]fiber.Map, len(examples))
	for i, e := range examples {
		out[i] = fiber.Map{"minutos": e.Minutes, "monto": e.Amount}
	}
	return c.JSON(out)
}

// RegisterRateAdminRoutes mounts the admin-only rate management routes on a router already
// protected by AuthMiddleware and WebAccount.
func RegisterRateAdminRoutes(api fiber.Router, svc *rates.Service) {
	admin := api.Group("/admin/rates", middleware.RequireRole(usermgmt.RoleAdmin))
	admin.Get("/", ListRateCodes(svc))
	admin.Post("/", CreateRateCode(svc))
	admin.Post("/preview", PreviewRate)
	admin.Put("/:codigo", ReplaceRateCode(svc))
	admin.Post("/:codigo/deactivate", DeactivateRateCode(svc))
}
