package handlers

import (
	"errors"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/parqueo/api/internal/domain/models"
	"github.com/parqueo/api/internal/repository"
)

func stubMovements(t *testing.T, page repository.MovementPage, err error) *repository.MovementFilter {
	t.Helper()
	filter := &repository.MovementFilter{}
	orig := getMovements
	getMovements = func(f repository.MovementFilter, pageNo, pageSize int) (repository.MovementPage, error) {
		*filter = f
		return page, err
	}
	t.Cleanup(func() { getMovements = orig })
	return filter
}

func movementsApp() *fiber.App {
	app := rateChangeApp(service(nil))
	app.Get("/movements", GetMovements)
	return app
}

func TestGetMovementsKeepsItsFiltersAndFieldsAndAddsTheMembershipOnes(t *testing.T) {
	page := repository.MovementPage{
		Movements:          []models.Movement{{PagoID: "a", CodigoPresup: 9001, Membresia: "visita", TarifaDescripcion: "Monthly"}},
		TotalCount:         1,
		TotalIngresos:      40,
		IngresosMembresias: 25,
	}
	filter := stubMovements(t, page, nil)

	status, payload := send(t, movementsApp(), "GET", "/movements?fecha_inicio=2026-12-01&fecha_fin=2026-12-05&estado=activos&tipo=otros&tarifa_id=7&proyeccion=true&membresia=visitas&page=2&pageSize=5", "")

	if status != 200 {
		t.Fatalf("expected 200, got %d %v", status, payload)
	}
	want := repository.MovementFilter{FechaInicio: "2026-12-01", FechaFin: "2026-12-05", Estado: "activos", Tipo: "otros", TarifaID: 7, Proyeccion: true, Membresia: "visitas", UbicacionID: 8}
	if *filter != want {
		t.Fatalf("unexpected filter %+v", *filter)
	}
	for key, value := range map[string]any{"total_count": float64(1), "total_ingresos": float64(40), "total_ingresos_membresias": float64(25), "total_ingresos_parqueo": float64(15), "page": float64(2), "page_size": float64(5)} {
		if payload[key] != value {
			t.Errorf("%s: expected %v, got %v", key, value, payload[key])
		}
	}
	rows, _ := payload["movements"].([]any)
	row, _ := rows[0].(map[string]any)
	if len(rows) != 1 || row["pago_id"] != "a" || row["tarifa_descripcion"] != "Monthly" || row["membresia"] != "visita" {
		t.Fatalf("unexpected movements %v", payload["movements"])
	}
}

func TestGetMovementsDefaultsStayUnfiltered(t *testing.T) {
	filter := stubMovements(t, repository.MovementPage{Movements: []models.Movement{}}, nil)

	status, _ := send(t, movementsApp(), "GET", "/movements", "")

	if status != 200 || filter.Tipo != "normal" || filter.Membresia != "" || filter.Estado != "" {
		t.Fatalf("unexpected defaults %d %+v", status, *filter)
	}
}

func TestGetMovementsRejectsAnUnknownMembershipFilterAndReportsFailures(t *testing.T) {
	stubMovements(t, repository.MovementPage{}, nil)
	if status, payload := send(t, movementsApp(), "GET", "/movements?membresia=otro", ""); status != 400 || payload["error"] == nil {
		t.Fatalf("expected 400, got %d %v", status, payload)
	}

	stubMovements(t, repository.MovementPage{}, errors.New("db down"))
	if status, _ := send(t, movementsApp(), "GET", "/movements", ""); status != 500 {
		t.Fatalf("expected 500, got %d", status)
	}
}
