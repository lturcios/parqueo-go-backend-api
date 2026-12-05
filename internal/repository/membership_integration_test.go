//go:build integration

package repository

// Integration test of the membership SQL (list, detail, courtesy chaining, plate change,
// budget code conflicts and their locks, income split) on a real MySQL. It only runs with
// -tags integration and PARQUEO_TEST_MYSQL_DSN set, and it DELETES every row of the parqueo
// tables, so the database name must end with "_test". See docs/memberships-api.md.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	drv "github.com/go-sql-driver/mysql"
	"github.com/parqueo/api/internal/database"
	"github.com/parqueo/api/internal/membership"
	"github.com/parqueo/api/internal/rates"
	"github.com/parqueo/api/internal/report"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openIntegrationDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("PARQUEO_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("PARQUEO_TEST_MYSQL_DSN is not set")
	}
	cfg, err := drv.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("PARQUEO_TEST_MYSQL_DSN: %v", err)
	}
	if !strings.HasSuffix(cfg.DBName, "_test") {
		t.Fatalf("refusing to wipe database %q: its name must end with _test", cfg.DBName)
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestMembershipsIntegration(t *testing.T) {
	db := openIntegrationDB(t)
	database.DB = db
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if err := db.Exec(sql, args...).Error; err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec("SET FOREIGN_KEY_CHECKS=0")
	for _, tb := range []string{"parkmembresias_placas", "parkmembresias_periodos", "parkmembresias", "parkplanesmembresia", "parkmovimientos", "parktarifas", "parkusuarios", "parkubicaciones", "instituciones"} {
		exec("DELETE FROM " + tb)
	}
	exec("SET FOREIGN_KEY_CHECKS=1")
	exec("INSERT INTO instituciones (id, nombre) VALUES (1,'I1'),(2,'I2')")
	exec("INSERT INTO parkubicaciones (id, descripcion, institucion_id_fk) VALUES (8,'Loc 8',1),(20,'Loc 20',2)")
	exec("INSERT INTO parkusuarios (email, nombre, password, institucion_id_fk, ubicacion_id_fk) VALUES ('admin@x.com','A','x',1,8),('other@x.com','O','x',2,20)")
	exec("INSERT INTO parktarifas (institucion_id_fk, codigo_presup, descripcion, precio_unitario, tiempo_minimo, tiempo_maximo, tiempo_tolerancia, periodo, vigencia, vigente, ubicacion_id_fk) VALUES (1,1001,'AUTO',1,1,1,0,'H','2026-01-01',1,8),(1,1001,'AUTO',0.5,2,99,0,'H','2026-01-01',1,8)")

	svc := membership.NewService(MembershipStore{})
	svc.Now = func() time.Time { return time.Date(2026, 12, 5, 10, 0, 0, 0, membership.LocalZone) }
	asPlans := func(code int, desc string) membership.Plan {
		return membership.Plan{Code: code, Description: desc, Duration: 1, Unit: "M", Price: 25, Active: true}
	}

	// Plans and the code rules.
	if _, err := svc.CreatePlan(ctx, 1, asPlans(1001, "bad")); !errors.Is(err, membership.ErrRateCode) {
		t.Fatalf("rate code: %v", err)
	}
	p1, err := svc.CreatePlan(ctx, 1, asPlans(9001, "Mensual"))
	if err != nil || p1.ID == 0 {
		t.Fatalf("create plan: %+v %v", p1, err)
	}
	if _, err := svc.CreatePlan(ctx, 1, asPlans(9001, "dup")); !errors.Is(err, membership.ErrPlanCode) {
		t.Fatalf("plan code: %v", err)
	}
	if _, err := svc.CreatePlan(ctx, 2, asPlans(9001, "other institution ok")); err != nil {
		t.Fatalf("another institution may reuse a code: %v", err)
	}
	if upd, err := svc.UpdatePlan(ctx, 1, p1.ID, membership.Plan{Description: "Mensual VIP", Duration: 2, Unit: "m", Price: 40, Active: false}); err != nil || upd.Code != 9001 {
		t.Fatalf("update plan: %+v %v", upd, err)
	}
	if _, err := svc.UpdatePlan(ctx, 2, p1.ID, asPlans(0, "x")); !errors.Is(err, membership.ErrPlanNotFound) {
		t.Fatalf("a plan of another institution: %v", err)
	}
	if _, err := svc.UpdatePlan(ctx, 1, p1.ID, membership.Plan{Description: "Mensual", Duration: 1, Unit: "M", Price: 25, Active: true}); err != nil {
		t.Fatal(err)
	}
	plans, _ := svc.Plans(ctx, 1)
	if len(plans) != 1 || plans[0].Description != "Mensual" || !plans[0].Active || plans[0].Price != 25 {
		t.Fatalf("plans: %+v", plans)
	}
	rs := rates.NewService(RateStore{})
	d := rates.Draft{Code: 9001, Description: "X", Period: "H", Tiers: []rates.Tier{{Min: 1, Max: 9, Price: 1}}}
	if _, err := rs.Create(ctx, 1, 8, d); !errors.Is(err, rates.ErrPlanCode) {
		t.Fatalf("rate over plan code: %v", err)
	}
	d.Code = 1002
	if _, err := rs.Create(ctx, 1, 8, d); err != nil {
		t.Fatalf("ordinary rate: %v", err)
	}
	if ok, err := (RateCatalog{}).IsPlanCode(9001, 8); err != nil || !ok {
		t.Fatalf("IsPlanCode: %v %v", ok, err)
	}
	if ok, _ := (RateCatalog{}).IsPlanCode(1001, 8); ok {
		t.Fatal("a rate code is not a plan code")
	}

	// Memberships.
	exec("INSERT INTO parkmembresias (id, institucion_id_fk, placa) VALUES (7,1,'P123ABC'),(8,1,'SOON111'),(9,1,'OLD2222'),(10,1,'TAKEN123'),(11,2,'ZZZ999')")
	per := func(id string, m int, tipo, ini, fin string) {
		exec("INSERT INTO parkmembresias_periodos (id, membresia_id_fk, tipo, plan_id_fk, inicio, fin, monto, motivo, usuario, fecha_hora_venta) VALUES (?,?,?,?,?,?,25,?, 'admin@x.com','2026-11-20 08:15:00')",
			id, m, tipo, map[bool]any{true: nil, false: p1.ID}[tipo == "cortesia"], ini, fin, map[bool]any{true: "gift", false: nil}[tipo == "cortesia"])
	}
	per("p-7a", 7, "compra", "2026-11-20", "2026-12-19")
	per("p-8a", 8, "compra", "2026-11-10", "2026-12-09")
	per("p-9a", 9, "compra", "2026-10-01", "2026-10-31")
	per("p-10a", 10, "compra", "2026-12-01", "2026-12-31")
	per("p-11a", 11, "compra", "2026-12-01", "2026-12-31")
	rows, err := svc.List(ctx, 1, membership.ListFilter{})
	if err != nil || len(rows) != 3 || rows[0].Plate != "SOON111" || rows[0].State != "por_vencer" || rows[0].PlanDescription != "Mensual" || rows[0].DaysLeft != 4 {
		t.Fatalf("default list: %+v %v", rows, err)
	}
	if rows, _ := svc.List(ctx, 1, membership.ListFilter{State: "vencida"}); len(rows) != 1 || rows[0].Plate != "OLD2222" {
		t.Fatalf("expired: %+v", rows)
	}
	if rows, _ := svc.List(ctx, 1, membership.ListFilter{State: "todas", Plate: "p-12"}); len(rows) != 1 || rows[0].Plate != "P123ABC" {
		t.Fatalf("plate filter: %+v", rows)
	}
	view, err := svc.Get(ctx, 1, 7)
	if err != nil || view.Plate != "P123ABC" || len(view.Periods) != 1 || view.Periods[0].Start.Format("2006-01-02") != "2026-11-20" || view.Periods[0].SoldAt != "2026-11-20T08:15:00" || !view.PlateChange.Available {
		t.Fatalf("get: %+v %v", view, err)
	}
	if _, err := svc.Get(ctx, 2, 7); !errors.Is(err, membership.ErrNotFound) {
		t.Fatalf("another institution: %v", err)
	}

	// Courtesy: concurrent grants chain one after another.
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = svc.Courtesy(ctx, 1, 7, 1, fmt.Sprintf("gift %d", i), "admin@x.com")
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Errorf("courtesy %d: %v", i, e)
		}
	}
	view, _ = svc.Get(ctx, 1, 7)
	if len(view.Periods) != 7 || view.End.Format("2006-01-02") != "2026-12-25" {
		t.Fatalf("expected 7 contiguous periods ending 2026-12-25, got %d ending %s", len(view.Periods), view.End.Format("2006-01-02"))
	}
	for i := 1; i < len(view.Periods); i++ {
		if !view.Periods[i].Start.Equal(view.Periods[i-1].End.AddDate(0, 0, 1)) {
			t.Errorf("period %d is not chained: %v after %v", i, view.Periods[i].Start, view.Periods[i-1].End)
		}
	}
	if c := view.Periods[1]; c.Type != "cortesia" || c.PlanID != nil || c.Amount != 0 || c.LocationID != nil || c.User != "admin@x.com" || c.Reason == "" {
		t.Fatalf("courtesy period: %+v", c)
	}
	if view.PlanDescription != "Mensual" {
		t.Fatalf("a courtesy keeps the paid plan, got %q", view.PlanDescription)
	}
	if _, err := svc.Courtesy(ctx, 2, 7, 1, "x", "admin@x.com"); !errors.Is(err, membership.ErrNotFound) {
		t.Fatalf("another institution: %v", err)
	}
	// Expired membership: starts today.
	if _, err := svc.Courtesy(ctx, 1, 9, 3, "late", "admin@x.com"); err != nil {
		t.Fatal(err)
	}
	if v, _ := svc.Get(ctx, 1, 9); v.End.Format("2006-01-02") != "2026-12-07" {
		t.Fatalf("expired courtesy end: %s", v.End.Format("2006-01-02"))
	}

	// Plate change.
	req := func(plate string) membership.PlateChangeRequest {
		return membership.PlateChangeRequest{NewPlate: plate, Observations: "obs", User: "admin@x.com"}
	}
	if _, err := svc.ChangePlate(ctx, 1, 7, req("taken-123")); !errors.Is(err, membership.ErrPlateTaken) {
		t.Fatalf("taken: %v", err)
	}
	if _, err := svc.ChangePlate(ctx, 1, 9, req("NEW1234")); !errors.Is(err, membership.ErrNoPaidPeriod) {
		t.Fatalf("a courtesy-only membership: %v", err)
	}
	rec, err := svc.ChangePlate(ctx, 1, 7, req("xyz-987"))
	if err != nil || rec.PeriodID != "p-7a" || rec.PreviousPlate != "P123ABC" || rec.NewPlate != "XYZ987" {
		t.Fatalf("plate change: %+v %v", rec, err)
	}
	if _, err := svc.ChangePlate(ctx, 1, 7, req("QWE456")); !errors.Is(err, membership.ErrPlateAlreadyChanged) {
		t.Fatalf("second change: %v", err)
	}
	view, _ = svc.Get(ctx, 1, 7)
	if view.Plate != "XYZ987" || len(view.Plates) != 1 || view.Plates[0].Observations != "obs" || view.Plates[0].At == "" || view.PlateChange.Available {
		t.Fatalf("after the change: %+v", view)
	}
	// The unique keys themselves map to the errors (bypassing the service pre-checks).
	err = MembershipStore{}.Locked(ctx, 1, 8, func(l membership.Locked) error {
		return l.ChangePlate(ctx, membership.PlateChange{PeriodID: "p-8a", Previous: "SOON111", Next: "TAKEN123", Observations: "o", User: "admin@x.com", At: "2026-12-05T10:00:00"})
	})
	if !errors.Is(err, membership.ErrPlateTaken) {
		t.Fatalf("uq_membresias_placa: %v", err)
	}
	err = MembershipStore{}.Locked(ctx, 1, 8, func(l membership.Locked) error {
		return l.ChangePlate(ctx, membership.PlateChange{PeriodID: "p-7a", Previous: "SOON111", Next: "FRESH123", Observations: "o", User: "admin@x.com", At: "2026-12-05T10:00:00"})
	})
	if !errors.Is(err, membership.ErrPlateAlreadyChanged) {
		t.Fatalf("uq_placas_periodo: %v", err)
	}
	if v, _ := svc.Get(ctx, 1, 8); v.Plate != "SOON111" {
		t.Fatalf("failed changes must roll back, plate is %s", v.Plate)
	}

	// Movements, flags, descriptions, totals, filter, projection, dashboard and report.
	mov := func(id string, code int, loc int, amount float64, closed bool, anulled bool) {
		sale := "NULL"
		if closed {
			sale = "NOW(6)"
		}
		an := "NULL"
		if anulled {
			an = "NOW(6)"
		}
		exec(fmt.Sprintf("INSERT INTO parkmovimientos (pago_id, fecha_horaentra, fecha_horasale, codigo_presup, placa, precio_unitario, monto_total, serie_entrada, ubicacion_id_fk, usuario_entrada, fecha_hora_anula, tiempo_minutos) VALUES (?, NOW(6), %s, ?, 'ABC123', 0, ?, 'E', ?, ?, %s, 0)", sale, an),
			id, code, amount, loc, map[int]string{8: "admin@x.com", 20: "other@x.com"}[loc])
	}
	mov("sale", 9001, 8, 25, true, false)
	mov("visit1", 9001, 8, 0, true, false)
	mov("visit2", 9001, 8, 0, false, false)
	mov("annulled", 9001, 8, 0, true, true)
	mov("tariff1", 1001, 8, 2, true, false)
	mov("tariff2", 1001, 8, 0, false, false)
	mov("foreign", 9001, 20, 0, false, false)

	page, err := GetMovements(MovementFilter{UbicacionID: 8, Tipo: "normal"}, 1, 50)
	if err != nil || len(page.Movements) != 6 || page.TotalCount != 6 || page.TotalIngresos != 27 || page.IngresosMembresias != 25 {
		t.Fatalf("movements: %d rows, total %v/%v/%v, err %v", len(page.Movements), page.TotalCount, page.TotalIngresos, page.IngresosMembresias, err)
	}
	byID := map[string][2]string{}
	for _, m := range page.Movements {
		byID[m.PagoID] = [2]string{m.TarifaDescripcion, m.Membresia}
	}
	want := map[string][2]string{
		"sale": {"Mensual", "venta"}, "visit1": {"Mensual", "visita"}, "visit2": {"Mensual", "visita"}, "annulled": {"Mensual", ""},
		"tariff1": {"AUTO", ""}, "tariff2": {"AUTO", ""},
	}
	for id, w := range want {
		if byID[id] != w {
			t.Errorf("%s: expected %v, got %v", id, w, byID[id])
		}
	}
	if page, _ := GetMovements(MovementFilter{UbicacionID: 20, Tipo: "normal"}, 1, 50); len(page.Movements) != 1 || page.Movements[0].Membresia != "visita" || page.Movements[0].TarifaDescripcion != "other institution ok" {
		t.Fatalf("location 20 (institution 2 has its own plan 9001): %+v", page.Movements)
	}
	page, _ = GetMovements(MovementFilter{UbicacionID: 8, Tipo: "normal", Membresia: MembershipVisits}, 1, 50)
	if len(page.Movements) != 2 || page.TotalCount != 2 || page.TotalIngresos != 0 {
		t.Fatalf("visits filter: %d rows, %v", len(page.Movements), page.TotalCount)
	}
	// A free plan's sale ticket charges $0 but is still a sale: its pagoId is a period's pago_id.
	mov("freesale", 9001, 8, 0, true, false)
	exec("INSERT INTO parkmembresias_periodos (id, membresia_id_fk, tipo, plan_id_fk, inicio, fin, monto, pago_id, usuario, fecha_hora_venta) VALUES ('p-free', 9, 'compra', ?, '2026-09-01', '2026-09-30', 0, 'freesale', 'admin@x.com', '2026-09-01 08:00:00')", p1.ID)
	page, _ = GetMovements(MovementFilter{UbicacionID: 8, Tipo: "normal", Membresia: MembershipSales}, 1, 50)
	sales := map[string]bool{}
	for _, m := range page.Movements {
		sales[m.PagoID] = m.Membresia == "venta"
	}
	if len(page.Movements) != 2 || !sales["sale"] || !sales["freesale"] {
		t.Fatalf("a free plan sale is a sale, not a visit: %+v", page.Movements)
	}
	exec("DELETE FROM parkmembresias_periodos WHERE id = 'p-free'")
	exec("DELETE FROM parkmovimientos WHERE pago_id = 'freesale'")

	page, _ = GetMovements(MovementFilter{UbicacionID: 8, Tipo: "normal", Membresia: MembershipSales}, 1, 50)
	if len(page.Movements) != 1 || page.IngresosMembresias != 25 {
		t.Fatalf("sales filter: %+v", page)
	}
	page, err = GetMovements(MovementFilter{UbicacionID: 8, Tipo: "normal", Estado: "activos"}, 1, 50)
	if err != nil || len(page.Movements) != 2 {
		t.Fatalf("active: %d %v", len(page.Movements), err)
	}
	for _, m := range page.Movements {
		if m.PagoID == "visit2" && m.MontoTotal != 0 {
			t.Errorf("an active membership visit projects $0, got %v", m.MontoTotal)
		}
	}

	stats, err := GetDashboardStats(8)
	if err != nil || stats.Total != 6 || stats.Ingresos != 27 || stats.IngresosMembresias != 25 || stats.IngresosParqueo != 2 || stats.VisitasMembresia != 2 {
		t.Fatalf("stats: %+v %v", stats, err)
	}
	now := time.Now()
	jornada := report.Jornada{After: now.Add(-24 * time.Hour).Format("2006-01-02 15:04:05"), Until: now.Add(24 * time.Hour).Format("2006-01-02 15:04:05")}
	rep, err := GetReportMovements(8, "todos", MembershipVisits, jornada, 100)
	if err != nil || len(rep) != 2 || rep[0].TarifaDescripcion != "Mensual" || rep[0].Membresia != "visita" {
		t.Fatalf("report visits: %+v %v", rep, err)
	}
	rep, _ = GetReportMovements(8, "todos", "", jornada, 100)
	sum := report.Summarize(rep)
	if len(rep) != 6 || sum.Ingresos != 27 || sum.IngresosMembresias != 25 || sum.IngresosParqueo != 2 || sum.VentasMembresia != 1 || sum.VisitasMembresia != 2 {
		t.Fatalf("report summary: %d rows %+v", len(rep), sum)
	}

	// Budget codes: concurrent plan and rate creations of one code, the institution lock
	// serializes the check and the write, so exactly one of them wins.
	const raceCode = 7777
	var race sync.WaitGroup
	raceErrs := make([]error, 12)
	for i := range raceErrs {
		race.Add(1)
		go func(i int) {
			defer race.Done()
			if i%2 == 0 {
				_, raceErrs[i] = svc.CreatePlan(ctx, 1, asPlans(raceCode, fmt.Sprintf("race %d", i)))
				return
			}
			rd := rates.Draft{Code: raceCode, Description: "RACE", Period: "H", Tiers: []rates.Tier{{Min: 1, Max: 9, Price: 1}}}
			_, raceErrs[i] = rs.Create(ctx, 1, 8, rd)
		}(i)
	}
	race.Wait()
	wins := 0
	for i, e := range raceErrs {
		switch {
		case e == nil:
			wins++
		case i%2 == 0 && (errors.Is(e, membership.ErrPlanCode) || errors.Is(e, membership.ErrRateCode)):
		case i%2 == 1 && errors.Is(e, rates.ErrPlanCode):
		case i%2 == 1 && errors.Is(e, rates.ErrExists):
		default:
			t.Errorf("creation %d: unexpected error %v", i, e)
		}
	}
	var usedBy int64
	db.Raw("SELECT (SELECT COUNT(*) FROM parkplanesmembresia WHERE institucion_id_fk = 1 AND codigo_presup = ?) + (SELECT COUNT(DISTINCT ubicacion_id_fk) FROM parktarifas WHERE institucion_id_fk = 1 AND codigo_presup = ? AND vigente = 1)", raceCode, raceCode).Scan(&usedBy)
	if wins != 1 || usedBy != 1 {
		t.Fatalf("exactly one creation of code %d must win, got %d wins and %d owners", raceCode, wins, usedBy)
	}

	// A duplicate key on the plan table (uq_planes_codigo in the migration) maps to the plan code
	// conflict: the insert alone, past the check.
	err = db.Transaction(func(tx *gorm.DB) error {
		_, err := insertPlan(tx, 1, asPlans(9001, "dup"))
		return err
	})
	if got := planWriteConflict(err); !errors.Is(got, membership.ErrPlanCode) {
		t.Fatalf("duplicate plan code must map to ErrPlanCode, got %v (%v)", got, err)
	}

	// A membership locked by someone else answers ErrBusy after one bounded wait, not after
	// three default timeouts.
	holder := db.Begin()
	if err := holder.Exec("SELECT id FROM parkmembresias WHERE id = 8 FOR UPDATE").Error; err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	_, err = svc.Courtesy(ctx, 1, 8, 1, "busy", "admin@x.com")
	waited := time.Since(began)
	holder.Rollback()
	if !errors.Is(err, membership.ErrBusy) || waited > 9*time.Second {
		t.Fatalf("expected ErrBusy after about %ds, got %v after %v", lockWaitSeconds, err, waited)
	}

	// The shortened wait must not stay on the pooled connection.
	one, err := gorm.Open(mysql.Open(os.Getenv("PARQUEO_TEST_MYSQL_DSN")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := one.DB()
	pool.SetMaxOpenConns(1)
	defer pool.Close()
	database.DB = one
	if _, err := svc.Courtesy(ctx, 1, 8, 1, "after", "admin@x.com"); err != nil {
		t.Fatal(err)
	}
	var session, global int
	one.Raw("SELECT @@session.innodb_lock_wait_timeout").Scan(&session)
	db.Raw("SELECT @@global.innodb_lock_wait_timeout").Scan(&global)
	database.DB = db
	if session != global {
		t.Fatalf("innodb_lock_wait_timeout leaked to the pool: session %d, default %d", session, global)
	}
}
