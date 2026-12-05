package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/parqueo/api/internal/domain/models"
	"github.com/parqueo/api/internal/ratechange"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

// dryRunDB returns a MySQL-dialect GORM handle that only builds SQL and never connects.
func dryRunDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(mysql.New(mysql.Config{
		DSN:                       "user:pass@tcp(127.0.0.1:1)/none",
		SkipInitializeWithVersion: true,
	}), &gorm.Config{DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true})
	if err != nil {
		t.Fatalf("open dry-run db: %v", err)
	}
	return db
}

// Rates with several tiers share codigo_presup; joining parktarifas used to
// multiply each movement by its number of tiers, inflating the count and revenue sum.
func TestMovementsQueryDoesNotMultiplyRowsByRateTiers(t *testing.T) {
	filters := []MovementFilter{
		{UbicacionID: 1},
		{UbicacionID: 1, Estado: "activos", FechaInicio: "2026-11-24", FechaFin: "2026-11-24"},
		{UbicacionID: 1, Tipo: "otros", TarifaID: 5},
	}

	for _, filter := range filters {
		db := dryRunDB(t)
		var count int64
		countSQL := movementsQuery(db, filter).Count(&count).Statement.SQL.String()
		if strings.Contains(strings.ToUpper(countSQL), "JOIN") {
			t.Errorf("count query must not join rate tiers, got: %s", countSQL)
		}

		var rows []map[string]any
		pageSQL := movementsQuery(dryRunDB(t), filter).Select(movementsSelect).Find(&rows).Statement.SQL.String()
		if strings.Contains(strings.ToUpper(pageSQL), "JOIN") {
			t.Errorf("page query must not join rate tiers, got: %s", pageSQL)
		}
		if !strings.Contains(pageSQL, "LIMIT 1) AS tarifa_descripcion") {
			t.Errorf("page query must pick a single rate description per movement, got: %s", pageSQL)
		}
	}
}

func projectionFixture() []models.Movement {
	exit := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	return []models.Movement{
		{PagoID: "open", FechaHoraEntra: exit.Add(-2 * time.Hour), MontoTotal: 0},
		{PagoID: "closed", FechaHoraEntra: exit.Add(-3 * time.Hour), FechaHoraSale: &exit, FechaHoraPago: &exit, MontoTotal: 2.25},
	}
}

func fixedCalculator(entryTime time.Time, budgetCode int, locationID uint) (float64, uint, error) {
	return 9.99, 0, nil
}

func TestProjectOwedAmountsActiveFilterAlwaysProjects(t *testing.T) {
	movements := projectionFixture()[:1]

	projectOwedAmounts(movements, MovementFilter{Estado: "activos"}, fixedCalculator)

	if movements[0].MontoTotal != 9.99 {
		t.Fatalf("expected projected amount 9.99, got %v", movements[0].MontoTotal)
	}
}

func TestProjectOwedAmountsAllFilterWithoutProjectionKeepsStoredAmounts(t *testing.T) {
	movements := projectionFixture()

	projectOwedAmounts(movements, MovementFilter{Estado: "todos"}, fixedCalculator)

	if movements[0].MontoTotal != 0 || movements[1].MontoTotal != 2.25 {
		t.Fatalf("expected stored amounts 0 and 2.25, got %v and %v", movements[0].MontoTotal, movements[1].MontoTotal)
	}
}

func TestProjectOwedAmountsAllFilterWithProjectionOnlyProjectsOpenMovements(t *testing.T) {
	movements := projectionFixture()

	projectOwedAmounts(movements, MovementFilter{Estado: "todos", Proyeccion: true}, fixedCalculator)

	if movements[0].MontoTotal != 9.99 {
		t.Fatalf("expected open movement projected to 9.99, got %v", movements[0].MontoTotal)
	}
	if movements[1].MontoTotal != 2.25 {
		t.Fatalf("expected closed movement to keep 2.25, got %v", movements[1].MontoTotal)
	}
}

func TestProjectOwedAmountsReturnsCalculatorErrors(t *testing.T) {
	movements := projectionFixture()
	failing := func(entryTime time.Time, budgetCode int, locationID uint) (float64, uint, error) {
		return 0, 0, errors.New("rates query failed")
	}

	if err := projectOwedAmounts(movements, MovementFilter{Estado: "activos"}, failing); err == nil {
		t.Fatal("expected the rate lookup error to be returned")
	}
}

func TestCalculateOwedAmountReturnsDatabaseErrors(t *testing.T) {
	useUnreachableDB(t)

	if _, _, err := CalculateOwedAmount(time.Now().Add(-time.Hour), 1211300101, 1); err == nil {
		t.Fatal("expected an error when the database is unreachable")
	}
}

func TestVehicleRateQueryOnlyMatchesCurrentVehicleRatesOfTheLocation(t *testing.T) {
	var rates []models.Rate
	sql := vehicleRateQuery(dryRunDB(t), 1002, 8).Find(&rates).Statement.SQL.String()

	for _, want := range []string{"codigo_presup = ?", "ubicacion_id_fk = ?", "vigente = 1", "(iconfile IS NULL OR iconfile <= 10)", "ORDER BY tiempo_minimo ASC", "LIMIT ?"} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in vehicle rate query, got: %s", want, sql)
		}
	}
}

func TestRateChangeUpdateOnlyTouchesTheThreeFieldsOfAnOpenTicket(t *testing.T) {
	change := ratechange.Change{RateCode: 1002, UnitPrice: 1, Observations: "Tarifa cambiada de A a B por x el 2026-11-25 10:00"}
	stmt := rateChangeUpdate(dryRunDB(t), 8, "G5V._iBQMhib04_P", change).Statement
	sql := stmt.SQL.String()

	if !strings.HasPrefix(sql, "UPDATE `parkmovimientos` SET ") {
		t.Fatalf("expected an UPDATE of parkmovimientos, got: %s", sql)
	}
	set := sql[len("UPDATE `parkmovimientos` SET "):strings.Index(sql, " WHERE ")]
	for _, column := range strings.Split(set, ",") {
		name := strings.Trim(strings.TrimSpace(strings.SplitN(column, "=", 2)[0]), "`")
		if name != "codigo_presup" && name != "precio_unitario" && name != "observaciones" {
			t.Errorf("unexpected column %q in: %s", name, sql)
		}
	}
	if strings.Count(set, "=") != 3 {
		t.Errorf("expected exactly 3 columns, got: %s", set)
	}
	for _, want := range []string{"pago_id = ?", "ubicacion_id_fk = ?", "fecha_horasale IS NULL", "fecha_horapago IS NULL", "fecha_hora_anula IS NULL"} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in: %s", want, sql)
		}
	}
	if len(stmt.Vars) != 5 {
		t.Errorf("expected 3 values and 2 filters, got %v", stmt.Vars)
	}
}

func TestMovementMirrorStopsWhenTheRequestIsCancelled(t *testing.T) {
	useUnreachableDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	updated, err := MovementMirror{}.ApplyRateChange(ctx, 8, "G5V._iBQMhib04_P", ratechange.Change{RateCode: 1002})

	if err == nil || updated {
		t.Fatalf("expected a cancelled request to fail, got %v, %v", updated, err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("expected an immediate return, took %v", elapsed)
	}
}

func TestReportMovementsQueryUsesJornadaBounds(t *testing.T) {
	var rows []models.Movement
	stmt := reportMovementsQuery(dryRunDB(t), 8, "activos", "", "2026-11-24 15:00:00", "2026-11-25 15:00:00").Limit(10001).Find(&rows).Statement
	sql := stmt.SQL.String()

	for _, want := range []string{
		"p.ubicacion_id_fk = ?",
		"LOWER(p.placa) != ?",
		"p.fecha_horasale IS NULL",
		"p.fecha_horaentra > ? AND p.fecha_horaentra <= ?",
		"AS tarifa_descripcion",
		"ORDER BY p.fecha_horaentra ASC, p.pago_id ASC",
		"LIMIT ?",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in report query, got: %s", want, sql)
		}
	}
	if strings.Contains(sql, "DATE(") || strings.Contains(strings.ToUpper(sql), "JOIN") {
		t.Errorf("report query must not filter by calendar date nor join rates, got: %s", sql)
	}
	found := false
	for _, v := range stmt.Vars {
		if v == "2026-11-24 15:00:00" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected the jornada start among the query values, got %v", stmt.Vars)
	}
}

func TestOwedAmountUsesPeriodAndToleranceOfTheFirstTier(t *testing.T) {
	entry := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	tiers := []models.Rate{
		{TiempoMinimo: 1, TiempoMaximo: 1, PrecioUnitario: 10, Periodo: "D", TiempoTolerancia: 15},
		{TiempoMinimo: 2, TiempoMaximo: 30, PrecioUnitario: 8, Periodo: "D", TiempoTolerancia: 15},
	}
	cases := []struct {
		stay        time.Duration
		wantAmount  float64
		wantMinutes uint
	}{
		{15 * time.Minute, 0, 15},                   // within the tolerance
		{15*time.Minute + time.Second, 10, 16},      // first day
		{24*time.Hour + time.Minute, 18, 24*60 + 1}, // second day started
	}
	for _, c := range cases {
		amount, minutes := owedAmount(tiers, entry, entry.Add(c.stay))
		if amount != c.wantAmount || minutes != c.wantMinutes {
			t.Errorf("stay %v: got %.2f/%d, want %.2f/%d", c.stay, amount, minutes, c.wantAmount, c.wantMinutes)
		}
	}
}

func TestOwedAmountWithoutTiersIsZero(t *testing.T) {
	if amount, _ := owedAmount(nil, time.Now().Add(-time.Hour), time.Now()); amount != 0 {
		t.Fatalf("got %.2f, want 0", amount)
	}
}

func TestMovementsSelectResolvesPlanDescriptionsAndTheMembershipKindWithoutJoins(t *testing.T) {
	var rows []map[string]any
	sql := movementsQuery(dryRunDB(t), MovementFilter{UbicacionID: 1}).Select(movementsSelect).Find(&rows).Statement.SQL.String()

	for _, want := range []string{
		"LIMIT 1) AS tarifa_descripcion", // the tariff description is still resolved exactly as before
		"FROM parkplanesmembresia pl",
		"AS plan_descripcion",
		"AS membresia",
		"'venta'",
		"'visita'",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in: %s", want, sql)
		}
	}
	if strings.Contains(strings.ToUpper(sql), "JOIN") {
		t.Errorf("plan lookups must be subqueries, not joins that duplicate movements: %s", sql)
	}
}

func TestMovementsQueryFiltersMembershipVisitsAndSales(t *testing.T) {
	cases := map[string]string{"visitas": "visita", "ventas": "venta"}
	for filter, kind := range cases {
		var count int64
		stmt := movementsQuery(dryRunDB(t), MovementFilter{UbicacionID: 1, Membresia: filter}).Count(&count).Statement
		if !strings.Contains(stmt.SQL.String(), "FROM parkplanesmembresia pl") {
			t.Errorf("%s: expected the plan lookup in: %s", filter, stmt.SQL.String())
		}
		found := false
		for _, v := range stmt.Vars {
			found = found || v == kind
		}
		if !found {
			t.Errorf("%s: expected %q among the values %v", filter, kind, stmt.Vars)
		}
	}
	var count int64
	sql := movementsQuery(dryRunDB(t), MovementFilter{UbicacionID: 1}).Count(&count).Statement.SQL.String()
	if strings.Contains(sql, "parkplanesmembresia") {
		t.Errorf("without the filter the count must not look at plans: %s", sql)
	}
}

func TestPlanDescriptionsFillMovementsWithoutATariff(t *testing.T) {
	movements := []models.Movement{
		{PagoID: "tariff", TarifaDescripcion: "MOTO", PlanDescripcion: ""},
		{PagoID: "plan", TarifaDescripcion: "", PlanDescripcion: "Membresía mensual"},
		{PagoID: "both", TarifaDescripcion: "AUTO", PlanDescripcion: "Membresía mensual"},
		{PagoID: "none"},
	}

	applyPlanDescriptions(movements)

	want := []string{"MOTO", "Membresía mensual", "AUTO", ""}
	for i, m := range movements {
		if m.TarifaDescripcion != want[i] {
			t.Errorf("%s: expected %q, got %q", m.PagoID, want[i], m.TarifaDescripcion)
		}
	}
}

func TestProjectOwedAmountsProjectsZeroForMembershipTickets(t *testing.T) {
	entry := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	movements := []models.Movement{
		{PagoID: "visit", FechaHoraEntra: entry, Membresia: "visita"},
		{PagoID: "vehicle", FechaHoraEntra: entry},
	}
	var calledFor []string
	calculate := func(entryTime time.Time, budgetCode int, locationID uint) (float64, uint, error) {
		calledFor = append(calledFor, "called")
		return 9.99, 0, nil
	}

	if err := projectOwedAmounts(movements, MovementFilter{Estado: "activos"}, calculate); err != nil {
		t.Fatal(err)
	}

	if movements[0].MontoTotal != 0 {
		t.Fatalf("a membership visit projects $0, got %v", movements[0].MontoTotal)
	}
	if movements[1].MontoTotal != 9.99 || len(calledFor) != 1 {
		t.Fatalf("an ordinary vehicle keeps projecting (got %v, %d lookups)", movements[1].MontoTotal, len(calledFor))
	}
}

func TestReportMovementsQueryFiltersMembershipVisits(t *testing.T) {
	var rows []models.Movement
	stmt := reportMovementsQuery(dryRunDB(t), 8, "todos", MembershipVisits, "2026-11-24 15:00:00", "2026-11-25 15:00:00").Find(&rows).Statement
	found := false
	for _, v := range stmt.Vars {
		found = found || v == "visita"
	}
	if !found || strings.Count(stmt.SQL.String(), "FROM parkplanesmembresia pl") < 3 {
		t.Errorf("expected the visit filter next to the plan columns, got: %s %v", stmt.SQL.String(), stmt.Vars)
	}
}
