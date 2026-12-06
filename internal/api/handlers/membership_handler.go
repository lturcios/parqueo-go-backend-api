package handlers

import (
	"errors"
	"log"
	"strconv"

	"github.com/gofiber/fiber/v2"
	"github.com/parqueo/api/internal/api/middleware"
	"github.com/parqueo/api/internal/membership"
	"github.com/parqueo/api/internal/usermgmt"
)

// The membership JSON uses the field names of the Java API the POS talks to (camelCase).

type planJSON struct {
	ID                   int     `json:"id"`
	CodigoPresupuestario int     `json:"codigoPresupuestario"`
	Descripcion          string  `json:"descripcion"`
	Duracion             int     `json:"duracion"`
	Unidad               string  `json:"unidad"`
	Precio               float64 `json:"precio"`
	Vigente              bool    `json:"vigente"`
}

func toPlanJSON(p membership.Plan) planJSON {
	return planJSON{ID: p.ID, CodigoPresupuestario: p.Code, Descripcion: p.Description, Duracion: p.Duration, Unidad: p.Unit, Precio: p.Price, Vigente: p.Active}
}

func (r planJSON) plan() membership.Plan {
	return membership.Plan{Code: r.CodigoPresupuestario, Description: r.Descripcion, Duration: r.Duracion, Unit: r.Unidad, Price: r.Precio, Active: r.Vigente}
}

type membershipListingJSON struct {
	ID              int    `json:"id"`
	Placa           string `json:"placa"`
	Fin             string `json:"fin"`
	Estado          string `json:"estado"`
	DiasRestantes   int    `json:"diasRestantes"`
	PlanDescripcion string `json:"planDescripcion"`
}

type periodJSON struct {
	ID              string  `json:"id"`
	Tipo            string  `json:"tipo"`
	PlanID          *int    `json:"planId"`
	PlanDescripcion string  `json:"planDescripcion"`
	Inicio          string  `json:"inicio"`
	Fin             string  `json:"fin"`
	Monto           float64 `json:"monto"`
	Motivo          string  `json:"motivo"`
	Usuario         string  `json:"usuario"`
	FechaHoraVenta  string  `json:"fechaHoraVenta"`
	UbicacionID     *uint   `json:"ubicacionId"`
	Ubicacion       string  `json:"ubicacion"`
}

func toPeriodJSON(p membership.Period) periodJSON {
	return periodJSON{
		ID: p.ID, Tipo: p.Type, PlanID: p.PlanID, PlanDescripcion: p.PlanDescription,
		Inicio: p.Start.Format(dayLayout), Fin: p.End.Format(dayLayout), Monto: p.Amount, Motivo: p.Reason, Usuario: p.User,
		FechaHoraVenta: p.SoldAt, UbicacionID: p.LocationID, Ubicacion: p.Location,
	}
}

type plateRecordJSON struct {
	PeriodoID     string `json:"periodoId"`
	PlacaAnterior string `json:"placaAnterior"`
	PlacaNueva    string `json:"placaNueva"`
	Observaciones string `json:"observaciones"`
	Usuario       string `json:"usuario"`
	FechaHora     string `json:"fechaHora"`
}

func toPlateRecordJSON(r membership.PlateRecord) plateRecordJSON {
	return plateRecordJSON{PeriodoID: r.PeriodID, PlacaAnterior: r.PreviousPlate, PlacaNueva: r.NewPlate, Observaciones: r.Observations, Usuario: r.User, FechaHora: r.At}
}

type plateChangeStatusJSON struct {
	Disponible             bool   `json:"disponible"`
	Motivo                 string `json:"motivo"`
	PlantillaObservaciones string `json:"plantillaObservaciones"`
}

type membershipViewJSON struct {
	ID              int                   `json:"id"`
	Placa           string                `json:"placa"`
	Fin             string                `json:"fin"`
	Estado          string                `json:"estado"`
	DiasRestantes   int                   `json:"diasRestantes"`
	PlanDescripcion string                `json:"planDescripcion"`
	Periodos        []periodJSON          `json:"periodos"`
	CambiosPlaca    []plateRecordJSON     `json:"cambiosPlaca"`
	CambioPlaca     plateChangeStatusJSON `json:"cambioPlaca"`
}

const dayLayout = "2006-01-02"

type courtesyRequest struct {
	Dias   int    `json:"dias"`
	Motivo string `json:"motivo"`
}

type plateChangeRequest struct {
	PlacaNueva    string `json:"placaNueva"`
	Observaciones string `json:"observaciones"`
}

// membershipError maps membership errors to HTTP responses.
func membershipError(c *fiber.Ctx, action string, err error) error {
	var verr membership.ValidationError
	switch {
	case errors.As(err, &verr):
		return c.Status(400).JSON(fiber.Map{"error": err.Error()})
	case errors.Is(err, membership.ErrNotFound), errors.Is(err, membership.ErrPlanNotFound):
		return c.Status(404).JSON(fiber.Map{"error": err.Error()})
	case errors.Is(err, membership.ErrRateCode), errors.Is(err, membership.ErrPlanCode), errors.Is(err, membership.ErrBusy),
		errors.Is(err, membership.ErrNoPaidPeriod), errors.Is(err, membership.ErrPlateAlreadyChanged), errors.Is(err, membership.ErrPlateTaken):
		return c.Status(409).JSON(fiber.Map{"error": err.Error()})
	default:
		log.Printf("memberships: %s failed: %v", action, err)
		return c.Status(500).JSON(fiber.Map{"error": "Internal server error"})
	}
}

func idParam(c *fiber.Ctx) (int, bool) {
	id, err := strconv.Atoi(c.Params("id"))
	return id, err == nil && id > 0
}

func badID(c *fiber.Ctx) error {
	return c.Status(400).JSON(fiber.Map{"error": "id must be a positive number"})
}

func badJSON(c *fiber.Ctx) error {
	return c.Status(400).JSON(fiber.Map{"error": "Cannot parse JSON"})
}

func ListMembershipPlans(svc *membership.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		account, _ := middleware.CurrentAccount(c)
		plans, err := svc.Plans(c.UserContext(), account.InstitutionID)
		if err != nil {
			return membershipError(c, "list plans", err)
		}
		out := make([]planJSON, len(plans))
		for i, p := range plans {
			out[i] = toPlanJSON(p)
		}
		return c.JSON(out)
	}
}

func CreateMembershipPlan(svc *membership.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		var req planJSON
		if err := c.BodyParser(&req); err != nil {
			return badJSON(c)
		}
		account, _ := middleware.CurrentAccount(c)
		plan, err := svc.CreatePlan(c.UserContext(), account.InstitutionID, req.plan())
		if err != nil {
			return membershipError(c, "create plan", err)
		}
		return c.Status(fiber.StatusCreated).JSON(toPlanJSON(plan))
	}
}

func UpdateMembershipPlan(svc *membership.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		id, ok := idParam(c)
		if !ok {
			return badID(c)
		}
		var req planJSON
		if err := c.BodyParser(&req); err != nil {
			return badJSON(c)
		}
		account, _ := middleware.CurrentAccount(c)
		plan, err := svc.UpdatePlan(c.UserContext(), account.InstitutionID, id, req.plan())
		if err != nil {
			return membershipError(c, "update plan", err)
		}
		return c.JSON(toPlanJSON(plan))
	}
}

func ListMemberships(svc *membership.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		account, _ := middleware.CurrentAccount(c)
		rows, err := svc.List(c.UserContext(), account.InstitutionID, membership.ListFilter{State: c.Query("estado"), Plate: c.Query("placa")})
		if err != nil {
			return membershipError(c, "list", err)
		}
		out := make([]membershipListingJSON, len(rows))
		for i, r := range rows {
			out[i] = membershipListingJSON{ID: r.ID, Placa: r.Plate, Fin: r.End.Format(dayLayout), Estado: r.State, DiasRestantes: r.DaysLeft, PlanDescripcion: r.PlanDescription}
		}
		return c.JSON(out)
	}
}

func GetMembership(svc *membership.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		id, ok := idParam(c)
		if !ok {
			return badID(c)
		}
		account, _ := middleware.CurrentAccount(c)
		v, err := svc.Get(c.UserContext(), account.InstitutionID, id)
		if err != nil {
			return membershipError(c, "get", err)
		}
		out := membershipViewJSON{
			ID: v.ID, Placa: v.Plate, Estado: v.State, DiasRestantes: v.DaysLeft, PlanDescripcion: v.PlanDescription,
			Periodos: make([]periodJSON, len(v.Periods)), CambiosPlaca: make([]plateRecordJSON, len(v.Plates)),
			CambioPlaca: plateChangeStatusJSON{Disponible: v.PlateChange.Available, Motivo: v.PlateChange.Reason, PlantillaObservaciones: v.PlateChange.Template},
		}
		if !v.End.IsZero() {
			out.Fin = v.End.Format(dayLayout)
		}
		for i, p := range v.Periods {
			out.Periodos[i] = toPeriodJSON(p)
		}
		for i, r := range v.Plates {
			out.CambiosPlaca[i] = toPlateRecordJSON(r)
		}
		return c.JSON(out)
	}
}

func GrantCourtesy(svc *membership.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		id, ok := idParam(c)
		if !ok {
			return badID(c)
		}
		var req courtesyRequest
		if err := c.BodyParser(&req); err != nil {
			return badJSON(c)
		}
		account, _ := middleware.CurrentAccount(c)
		period, err := svc.Courtesy(c.UserContext(), account.InstitutionID, id, req.Dias, req.Motivo, account.Email)
		if err != nil {
			return membershipError(c, "courtesy", err)
		}
		return c.Status(fiber.StatusCreated).JSON(toPeriodJSON(period))
	}
}

func ChangeMembershipPlate(svc *membership.Service) fiber.Handler {
	return func(c *fiber.Ctx) error {
		id, ok := idParam(c)
		if !ok {
			return badID(c)
		}
		var req plateChangeRequest
		if err := c.BodyParser(&req); err != nil {
			return badJSON(c)
		}
		account, _ := middleware.CurrentAccount(c)
		record, err := svc.ChangePlate(c.UserContext(), account.InstitutionID, id, membership.PlateChangeRequest{
			NewPlate: req.PlacaNueva, Observations: req.Observaciones, User: account.Email,
		})
		if err != nil {
			return membershipError(c, "plate change", err)
		}
		return c.Status(fiber.StatusCreated).JSON(toPlateRecordJSON(record))
	}
}

// RegisterMembershipRoutes mounts the membership routes on a router already protected by
// AuthMiddleware and WebAccount: admins and supervisors read, only admins change.
func RegisterMembershipRoutes(api fiber.Router, svc *membership.Service) {
	read := middleware.RequireRole(usermgmt.RoleAdmin, usermgmt.RoleSupervisor)
	write := middleware.RequireRole(usermgmt.RoleAdmin)

	api.Get("/membership-plans", read, ListMembershipPlans(svc))
	api.Post("/membership-plans", write, CreateMembershipPlan(svc))
	api.Put("/membership-plans/:id", write, UpdateMembershipPlan(svc))

	api.Get("/memberships", read, ListMemberships(svc))
	api.Get("/memberships/:id", read, GetMembership(svc))
	api.Post("/memberships/:id/courtesy", write, GrantCourtesy(svc))
	api.Post("/memberships/:id/plate-change", write, ChangeMembershipPlate(svc))
}
