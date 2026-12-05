package handlers

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/parqueo/api/internal/api/middleware"
	"github.com/parqueo/api/internal/membership"
	"github.com/parqueo/api/internal/usermgmt"
)

// memoryMemberships is an in-memory membership.Store of institution 1 (rate code 1001 exists,
// plate "TAKEN123" has a membership).
type memoryMemberships struct {
	plans    []membership.Plan
	details  map[int]*membership.Detail
	courtesy []membership.Courtesy
}

func (m *memoryMemberships) Plans(ctx context.Context, inst int16) ([]membership.Plan, error) {
	return m.plans, nil
}

func (m *memoryMemberships) CodeConflict(ctx context.Context, inst int16, code, exclude int) error {
	if code == 1001 {
		return membership.ErrRateCode
	}
	for _, p := range m.plans {
		if p.Code == code && p.ID != exclude {
			return membership.ErrPlanCode
		}
	}
	return nil
}

func (m *memoryMemberships) CreatePlan(ctx context.Context, inst int16, p membership.Plan) (membership.Plan, error) {
	p.ID = len(m.plans) + 1
	m.plans = append(m.plans, p)
	return p, nil
}

func (m *memoryMemberships) UpdatePlan(ctx context.Context, inst int16, p membership.Plan) error {
	m.plans[p.ID-1] = p
	return nil
}

func (m *memoryMemberships) Rows(ctx context.Context, inst int16, plate string) ([]membership.Row, error) {
	var rows []membership.Row
	for _, d := range m.details {
		if plate == "" || strings.Contains(d.Plate, plate) {
			end, _ := d.LatestEnd()
			rows = append(rows, membership.Row{ID: d.ID, Plate: d.Plate, End: end, PlanDescription: d.CurrentPlan()})
		}
	}
	return rows, nil
}

func (m *memoryMemberships) Detail(ctx context.Context, inst int16, id int) (membership.Detail, error) {
	if d, ok := m.details[id]; ok && inst == 1 {
		return *d, nil
	}
	return membership.Detail{}, membership.ErrNotFound
}

func (m *memoryMemberships) Locked(ctx context.Context, inst int16, id int, fn func(membership.Locked) error) error {
	d, ok := m.details[id]
	if !ok || inst != 1 {
		return membership.ErrNotFound
	}
	return fn(&memoryLocked{m, d})
}

type memoryLocked struct {
	m *memoryMemberships
	d *membership.Detail
}

func (l *memoryLocked) Detail(ctx context.Context) (membership.Detail, error) { return *l.d, nil }

func (l *memoryLocked) PlateTaken(ctx context.Context, plate string) (bool, error) {
	return plate == "TAKEN123", nil
}

func (l *memoryLocked) AddCourtesy(ctx context.Context, c membership.Courtesy) error {
	l.m.courtesy = append(l.m.courtesy, c)
	return nil
}

func (l *memoryLocked) ChangePlate(ctx context.Context, c membership.PlateChange) error {
	l.d.Plate = c.Next
	return nil
}

func memDay(s string) time.Time {
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return d
}

// membershipApp signs every request in as `as`; the clock reads 2026-12-05 10:00 local time.
func membershipApp(t *testing.T, as string) (*fiber.App, *memoryMemberships) {
	t.Helper()
	planID := 1
	store := &memoryMemberships{
		plans: []membership.Plan{{ID: 1, Code: 9001, Description: "Monthly", Duration: 1, Unit: "M", Price: 25, Active: true}},
		details: map[int]*membership.Detail{
			7: {ID: 7, Plate: "P123ABC", Periods: []membership.Period{{
				ID: "p1", Type: membership.TypeSale, PlanID: &planID, PlanDescription: "Monthly",
				Start: memDay("2026-11-20"), End: memDay("2026-12-19"), Amount: 25, User: "admin@example.com", SoldAt: "2026-11-20T08:15:00",
			}}},
			8: {ID: 8, Plate: "OLD2222", Periods: []membership.Period{{
				ID: "p2", Type: membership.TypeSale, PlanID: &planID, PlanDescription: "Monthly",
				Start: memDay("2026-10-01"), End: memDay("2026-10-31"), Amount: 25,
			}}},
		},
	}
	svc := membership.NewService(store)
	svc.Now = func() time.Time { return time.Date(2026, 12, 5, 10, 0, 0, 0, membership.LocalZone) }
	svc.NewID = func() string { return "11111111-2222-4333-8444-555555555555" }
	users := usermgmt.NewService(newMemoryUsers(t))
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("user", tokenFor(as))
		return c.Next()
	})
	app.Use(middleware.WebAccount(users.Account))
	RegisterMembershipRoutes(app, svc)
	return app, store
}

const validPlanBody = `{"codigoPresupuestario":9002,"descripcion":" Fifteen days ","duracion":15,"unidad":"d","precio":15.5,"vigente":true}`

func TestSupervisorsCanReadButNotChangeMemberships(t *testing.T) {
	app, _ := membershipApp(t, "super@example.com")
	for _, path := range []string{"/membership-plans", "/memberships", "/memberships/7"} {
		if status, _ := sendNoBody(t, app, "GET", path, ""); status == 403 {
			t.Fatalf("GET %s: a supervisor may read, got 403", path)
		}
	}
	for _, r := range []struct{ method, path, body string }{
		{"POST", "/membership-plans", validPlanBody},
		{"PUT", "/membership-plans/1", validPlanBody},
		{"POST", "/memberships/7/courtesy", `{"dias":5,"motivo":"ok"}`},
		{"POST", "/memberships/7/plate-change", `{"placaNueva":"XYZ987","observaciones":"ok"}`},
	} {
		if status, _ := send(t, app, r.method, r.path, r.body); status != 403 {
			t.Fatalf("%s %s: expected 403 for a supervisor, got %d", r.method, r.path, status)
		}
	}
}

func TestPlanRoutesCreateEditAndMapErrors(t *testing.T) {
	app, store := membershipApp(t, "admin@example.com")

	status, payload := send(t, app, "POST", "/membership-plans", validPlanBody)
	if status != 201 || payload["id"] != float64(2) || payload["descripcion"] != "Fifteen days" || payload["unidad"] != "D" || payload["precio"] != 15.5 || payload["codigoPresupuestario"] != float64(9002) || payload["vigente"] != true {
		t.Fatalf("create: unexpected %d %v", status, payload)
	}
	if len(store.plans) != 2 {
		t.Fatalf("expected the plan stored, got %+v", store.plans)
	}

	status, payload = send(t, app, "PUT", "/membership-plans/1", `{"descripcion":"Monthly VIP","duracion":1,"unidad":"M","precio":40,"vigente":false}`)
	if status != 200 || payload["codigoPresupuestario"] != float64(9001) || payload["vigente"] != false || store.plans[0].Price != 40 {
		t.Fatalf("edit: unexpected %d %v", status, payload)
	}

	for _, c := range []struct {
		name, method, path, body string
		status                   int
	}{
		{"rate code", "POST", "/membership-plans", `{"codigoPresupuestario":1001,"descripcion":"X","duracion":1,"unidad":"M","precio":1,"vigente":true}`, 409},
		{"plan code", "POST", "/membership-plans", `{"codigoPresupuestario":9001,"descripcion":"X","duracion":1,"unidad":"M","precio":1,"vigente":true}`, 409},
		{"bad unit", "POST", "/membership-plans", `{"codigoPresupuestario":9003,"descripcion":"X","duracion":1,"unidad":"W","precio":1,"vigente":true}`, 400},
		{"bad json", "POST", "/membership-plans", `{`, 400},
		{"unknown plan", "PUT", "/membership-plans/99", validPlanBody, 404},
		{"bad id", "PUT", "/membership-plans/abc", validPlanBody, 400},
		{"code change", "PUT", "/membership-plans/1", validPlanBody, 400},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, payload := send(t, app, c.method, c.path, c.body)
			if status != c.status {
				t.Fatalf("expected %d, got %d %v", c.status, status, payload)
			}
			if msg, _ := payload["error"].(string); msg == "" {
				t.Fatalf("expected an error message, got %v", payload)
			}
		})
	}
}

func TestListPlansReturnsEveryPlan(t *testing.T) {
	app, _ := membershipApp(t, "super@example.com")
	resp, err := app.Test(httptestRequest("GET", "/membership-plans", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var plans []map[string]any
	decodeJSON(t, resp.Body, &plans)
	if resp.StatusCode != 200 || len(plans) != 1 || plans[0]["descripcion"] != "Monthly" || plans[0]["duracion"] != float64(1) {
		t.Fatalf("unexpected plans %d %v", resp.StatusCode, plans)
	}
}

func listMemberships(t *testing.T, app *fiber.App, query string) []map[string]any {
	t.Helper()
	resp, err := app.Test(httptestRequest("GET", "/memberships"+query, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var rows []map[string]any
	decodeJSON(t, resp.Body, &rows)
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	return rows
}

func TestListMembershipsFiltersByStateAndPlate(t *testing.T) {
	app, _ := membershipApp(t, "super@example.com")

	rows := listMemberships(t, app, "")
	if len(rows) != 1 || rows[0]["placa"] != "P123ABC" || rows[0]["estado"] != "vigente" || rows[0]["fin"] != "2026-12-19" || rows[0]["diasRestantes"] != float64(14) || rows[0]["planDescripcion"] != "Monthly" || rows[0]["id"] != float64(7) {
		t.Fatalf("default list: unexpected %v", rows)
	}
	if rows := listMemberships(t, app, "?estado=vencida"); len(rows) != 1 || rows[0]["placa"] != "OLD2222" || rows[0]["estado"] != "vencida" {
		t.Fatalf("estado=vencida: unexpected %v", rows)
	}
	if rows := listMemberships(t, app, "?estado=todas"); len(rows) != 2 {
		t.Fatalf("estado=todas: unexpected %v", rows)
	}
	if rows := listMemberships(t, app, "?estado=todas&placa=old-22"); len(rows) != 1 || rows[0]["placa"] != "OLD2222" {
		t.Fatalf("placa filter: unexpected %v", rows)
	}
	if status, _ := send(t, app, "GET", "/memberships?estado=nope", ""); status != 400 {
		t.Fatalf("unknown estado: expected 400, got %d", status)
	}
}

func TestGetMembershipReturnsPeriodsAndPlateChangeStatus(t *testing.T) {
	app, _ := membershipApp(t, "super@example.com")

	status, payload := send(t, app, "GET", "/memberships/7", "")
	if status != 200 || payload["placa"] != "P123ABC" || payload["estado"] != "vigente" || payload["fin"] != "2026-12-19" {
		t.Fatalf("unexpected %d %v", status, payload)
	}
	periods, _ := payload["periodos"].([]any)
	if len(periods) != 1 {
		t.Fatalf("expected one period, got %v", payload["periodos"])
	}
	p := periods[0].(map[string]any)
	if p["id"] != "p1" || p["tipo"] != "compra" || p["planId"] != float64(1) || p["planDescripcion"] != "Monthly" || p["inicio"] != "2026-11-20" || p["fin"] != "2026-12-19" || p["monto"] != float64(25) || p["usuario"] != "admin@example.com" || p["fechaHoraVenta"] != "2026-11-20T08:15:00" {
		t.Fatalf("unexpected period %v", p)
	}
	change, _ := payload["cambioPlaca"].(map[string]any)
	if change["disponible"] != true || change["plantillaObservaciones"] != "Cambio de placa solicitado por el cliente: P123ABC → {nueva}" {
		t.Fatalf("unexpected plate change status %v", change)
	}
	if history, ok := payload["cambiosPlaca"].([]any); !ok || len(history) != 0 {
		t.Fatalf("the plate history must be an empty array, got %v", payload["cambiosPlaca"])
	}
	if status, _ := send(t, app, "GET", "/memberships/99", ""); status != 404 {
		t.Fatalf("unknown membership: expected 404, got %d", status)
	}
	if status, _ := send(t, app, "GET", "/memberships/abc", ""); status != 400 {
		t.Fatalf("bad id: expected 400, got %d", status)
	}
}

func TestCourtesyRouteGrantsDaysChainedAfterTheLatestEnd(t *testing.T) {
	app, store := membershipApp(t, "admin@example.com")

	status, payload := send(t, app, "POST", "/memberships/7/courtesy", `{"dias":10,"motivo":" Goodwill "}`)
	if status != 201 || payload["tipo"] != "cortesia" || payload["inicio"] != "2026-12-20" || payload["fin"] != "2026-12-29" || payload["monto"] != float64(0) || payload["motivo"] != "Goodwill" || payload["usuario"] != "admin@example.com" || payload["planId"] != nil {
		t.Fatalf("unexpected %d %v", status, payload)
	}
	if len(store.courtesy) != 1 || store.courtesy[0].ID != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("unexpected stored courtesy %+v", store.courtesy)
	}
	for _, c := range []struct {
		name, path, body string
		status           int
	}{
		{"zero days", "/memberships/7/courtesy", `{"dias":0,"motivo":"ok"}`, 400},
		{"missing reason", "/memberships/7/courtesy", `{"dias":5}`, 400},
		{"unknown membership", "/memberships/99/courtesy", `{"dias":5,"motivo":"ok"}`, 404},
		{"bad json", "/memberships/7/courtesy", `{`, 400},
	} {
		if status, _ := send(t, app, "POST", c.path, c.body); status != c.status {
			t.Errorf("%s: expected %d, got %d", c.name, c.status, status)
		}
	}
}

func TestPlateChangeRouteMapsRuleErrors(t *testing.T) {
	app, store := membershipApp(t, "admin@example.com")

	status, payload := send(t, app, "POST", "/memberships/7/plate-change", `{"placaNueva":"xyz-987","observaciones":"Changed car"}`)
	if status != 201 || payload["placaAnterior"] != "P123ABC" || payload["placaNueva"] != "XYZ987" || payload["observaciones"] != "Changed car" || payload["periodoId"] != "p1" || payload["usuario"] != "admin@example.com" {
		t.Fatalf("unexpected %d %v", status, payload)
	}
	if store.details[7].Plate != "XYZ987" {
		t.Fatalf("expected the plate stored, got %s", store.details[7].Plate)
	}
	for _, c := range []struct {
		name, path, body string
		status           int
	}{
		{"plate taken", "/memberships/8/plate-change", `{"placaNueva":"taken-123","observaciones":"ok"}`, 409},
		{"expired membership", "/memberships/8/plate-change", `{"placaNueva":"NEW1234","observaciones":"ok"}`, 409},
		{"same plate", "/memberships/7/plate-change", `{"placaNueva":"XYZ987","observaciones":"ok"}`, 400},
		{"missing observations", "/memberships/7/plate-change", `{"placaNueva":"QWE456"}`, 400},
		{"unknown membership", "/memberships/99/plate-change", `{"placaNueva":"QWE456","observaciones":"ok"}`, 404},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, payload := send(t, app, "POST", c.path, c.body)
			if status != c.status {
				t.Fatalf("expected %d, got %d %v", c.status, status, payload)
			}
			if msg, _ := payload["error"].(string); msg == "" {
				t.Fatalf("expected an error message, got %v", payload)
			}
		})
	}
}
