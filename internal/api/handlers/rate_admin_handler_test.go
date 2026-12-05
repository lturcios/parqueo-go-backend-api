package handlers

import (
	"context"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/parqueo/api/internal/api/middleware"
	"github.com/parqueo/api/internal/rates"
	"github.com/parqueo/api/internal/usermgmt"
)

// memoryRates is an in-memory rates.Store: location 8 belongs to institution 1.
type memoryRates struct {
	planCodes map[int]bool
	current   map[int]rates.Code
	open      map[int]bool
	created   *rates.Draft
}

func (m *memoryRates) LocationInInstitution(ctx context.Context, locationID uint, institutionID int16) (bool, error) {
	return locationID == 8 && institutionID == 1, nil
}

func (m *memoryRates) PlanCodeInUse(ctx context.Context, institutionID int16, code int) (bool, error) {
	return m.planCodes[code], nil
}

func (m *memoryRates) Current(ctx context.Context, locationID uint) ([]rates.Code, error) {
	var out []rates.Code
	for _, c := range m.current {
		out = append(out, c)
	}
	return out, nil
}

func (m *memoryRates) Create(ctx context.Context, institutionID int16, locationID uint, d rates.Draft, vigencia time.Time) error {
	if d.Code == 4242 {
		return rates.ErrBusy // another admin holds the lock
	}
	if _, ok := m.current[d.Code]; ok {
		return rates.ErrExists
	}
	m.created = &d
	m.current[d.Code] = rates.Code{Code: d.Code, Description: d.Description, Period: d.Period, Tiers: d.Tiers, Vigencia: vigencia}
	return nil
}

func (m *memoryRates) Replace(ctx context.Context, institutionID int16, locationID uint, d rates.Draft, vigencia time.Time) error {
	if _, ok := m.current[d.Code]; !ok {
		return rates.ErrNotFound
	}
	m.current[d.Code] = rates.Code{Code: d.Code, Description: d.Description, Period: d.Period, Tiers: d.Tiers, Vigencia: vigencia}
	return nil
}

func (m *memoryRates) Deactivate(ctx context.Context, locationID uint, code int) error {
	if _, ok := m.current[code]; !ok {
		return rates.ErrNotFound
	}
	if m.open[code] {
		return rates.ErrInUse
	}
	delete(m.current, code)
	return nil
}

func rateAdminApp(t *testing.T, as string) (*fiber.App, *memoryRates) {
	t.Helper()
	users := usermgmt.NewService(newMemoryUsers(t))
	store := &memoryRates{
		current:   map[int]rates.Code{1002: {Code: 1002, Description: "MOTO", Period: "H", IconFile: nil, Vigencia: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Tiers: []rates.Tier{{Min: 1, Max: 999, Price: 0.5}}}},
		open:      map[int]bool{1002: true},
		planCodes: map[int]bool{9001: true},
	}
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("user", tokenFor(as))
		return c.Next()
	})
	app.Use(middleware.WebAccount(users.Account))
	RegisterRateAdminRoutes(app, rates.NewService(store))
	return app, store
}

const validRateBody = `{"codigo_presup":2000,"descripcion":" PICKUP ","periodo":"h","tiempo_tolerancia":10,"iconfile":3,"referencia":"","tramos":[{"tiempo_minimo":1,"tiempo_maximo":1,"precio_unitario":1},{"tiempo_minimo":2,"tiempo_maximo":999,"precio_unitario":0.75}]}`

func TestSupervisorCannotManageRates(t *testing.T) {
	app, _ := rateAdminApp(t, "super@example.com")
	for _, r := range []struct{ method, path, body string }{
		{"GET", "/admin/rates?ubicacion_id=8", ""},
		{"POST", "/admin/rates?ubicacion_id=8", validRateBody},
		{"PUT", "/admin/rates/1002?ubicacion_id=8", validRateBody},
		{"POST", "/admin/rates/1002/deactivate?ubicacion_id=8", ""},
		{"POST", "/admin/rates/preview", `{"periodo":"H","tramos":[{"tiempo_minimo":1,"tiempo_maximo":1,"precio_unitario":1}]}`},
	} {
		if status, _ := send(t, app, r.method, r.path, r.body); status != 403 {
			t.Fatalf("%s %s: expected 403, got %d", r.method, r.path, status)
		}
	}
}

func TestListRateCodesReturnsTiersAndType(t *testing.T) {
	app, _ := rateAdminApp(t, "admin@example.com")
	resp, err := app.Test(httptestRequest("GET", "/admin/rates?ubicacion_id=8", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var codes []map[string]any
	decodeJSON(t, resp.Body, &codes)
	if resp.StatusCode != 200 || len(codes) != 1 {
		t.Fatalf("expected one code, got %d %v", resp.StatusCode, codes)
	}
	c := codes[0]
	if c["codigo_presup"] != float64(1002) || c["tipo"] != "vehiculo" || c["vigencia"] != "2026-01-02" {
		t.Fatalf("unexpected code %v", c)
	}
	if tramos, _ := c["tramos"].([]any); len(tramos) != 1 {
		t.Fatalf("expected one tier, got %v", c["tramos"])
	}
}

func TestCreateRateCodeNormalizesAndReturns201(t *testing.T) {
	app, store := rateAdminApp(t, "admin@example.com")
	status, payload := send(t, app, "POST", "/admin/rates?ubicacion_id=8", validRateBody)
	if status != 201 {
		t.Fatalf("expected 201, got %d %v", status, payload)
	}
	if payload["descripcion"] != "PICKUP" || payload["periodo"] != "H" || payload["tipo"] != "vehiculo" {
		t.Fatalf("unexpected body %v", payload)
	}
	if store.created == nil || store.created.Code != 2000 || len(store.created.Tiers) != 2 {
		t.Fatalf("unexpected stored draft %+v", store.created)
	}
}

func TestRateRoutesMapRuleErrors(t *testing.T) {
	cases := []struct {
		name, method, path, body string
		status                   int
	}{
		{"missing location", "GET", "/admin/rates", "", 400},
		{"foreign location", "GET", "/admin/rates?ubicacion_id=20", "", 400},
		{"gap in tiers", "POST", "/admin/rates?ubicacion_id=8", `{"codigo_presup":2000,"descripcion":"X","periodo":"H","tramos":[{"tiempo_minimo":1,"tiempo_maximo":1,"precio_unitario":1},{"tiempo_minimo":3,"tiempo_maximo":9,"precio_unitario":1}]}`, 400},
		{"current code", "POST", "/admin/rates?ubicacion_id=8", `{"codigo_presup":1002,"descripcion":"X","periodo":"H","tramos":[{"tiempo_minimo":1,"tiempo_maximo":9,"precio_unitario":1}]}`, 409},
		{"replace unknown", "PUT", "/admin/rates/7777?ubicacion_id=8", validRateBody, 404},
		{"replace bad code", "PUT", "/admin/rates/abc?ubicacion_id=8", validRateBody, 400},
		{"plan code on create", "POST", "/admin/rates?ubicacion_id=8", `{"codigo_presup":9001,"descripcion":"X","periodo":"H","tramos":[{"tiempo_minimo":1,"tiempo_maximo":9,"precio_unitario":1}]}`, 409},
		{"concurrent change", "POST", "/admin/rates?ubicacion_id=8", `{"codigo_presup":4242,"descripcion":"X","periodo":"H","tramos":[{"tiempo_minimo":1,"tiempo_maximo":9,"precio_unitario":1}]}`, 409},
		{"deactivate in use", "POST", "/admin/rates/1002/deactivate?ubicacion_id=8", "", 409},
		{"deactivate unknown", "POST", "/admin/rates/7777/deactivate?ubicacion_id=8", "", 404},
		{"preview bad period", "POST", "/admin/rates/preview", `{"periodo":"X","tramos":[{"tiempo_minimo":1,"tiempo_maximo":1,"precio_unitario":1}]}`, 400},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			app, _ := rateAdminApp(t, "admin@example.com")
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

func TestReplaceAndDeactivateSucceed(t *testing.T) {
	app, store := rateAdminApp(t, "admin@example.com")
	status, payload := send(t, app, "PUT", "/admin/rates/1002?ubicacion_id=8", validRateBody)
	if status != 200 || payload["codigo_presup"] != float64(1002) {
		t.Fatalf("replace: expected 200 keeping code 1002, got %d %v", status, payload)
	}
	store.open[1002] = false
	if status, _ := sendNoBody(t, app, "POST", "/admin/rates/1002/deactivate?ubicacion_id=8", ""); status != 204 {
		t.Fatalf("deactivate: expected 204, got %d", status)
	}
	if _, ok := store.current[1002]; ok {
		t.Fatal("expected the code to be retired")
	}
}

func TestPreviewRateReturnsCharges(t *testing.T) {
	app, _ := rateAdminApp(t, "admin@example.com")
	resp, err := app.Test(httptestRequest("POST", "/admin/rates/preview", `{"periodo":"H","tiempo_tolerancia":10,"tramos":[{"tiempo_minimo":1,"tiempo_maximo":1,"precio_unitario":1},{"tiempo_minimo":2,"tiempo_maximo":999,"precio_unitario":0.5}],"minutos":[10,11,61]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var examples []map[string]float64
	decodeJSON(t, resp.Body, &examples)
	want := []map[string]float64{{"minutos": 10, "monto": 0}, {"minutos": 11, "monto": 1}, {"minutos": 61, "monto": 1.5}}
	if resp.StatusCode != 200 || len(examples) != len(want) {
		t.Fatalf("unexpected response %d %v", resp.StatusCode, examples)
	}
	for i := range want {
		if examples[i]["minutos"] != want[i]["minutos"] || examples[i]["monto"] != want[i]["monto"] {
			t.Fatalf("example %d: got %v, want %v", i, examples[i], want[i])
		}
	}
}
