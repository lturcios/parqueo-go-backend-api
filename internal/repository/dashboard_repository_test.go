package repository

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/parqueo/api/internal/database"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// useUnreachableDB points the repository at a MySQL address that refuses connections,
// so every query fails the way it would if the database were down.
func useUnreachableDB(t *testing.T) {
	t.Helper()
	db, err := gorm.Open(mysql.New(mysql.Config{
		DSN:                       "user:pass@tcp(127.0.0.1:1)/none?timeout=1s",
		SkipInitializeWithVersion: true,
	}), &gorm.Config{DisableAutomaticPing: true, Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open unreachable db: %v", err)
	}
	original := database.DB
	database.DB = db
	t.Cleanup(func() { database.DB = original })
}

func TestGetDashboardStatsReturnsDatabaseErrors(t *testing.T) {
	useUnreachableDB(t)

	stats, err := GetDashboardStats(1)

	if err == nil {
		t.Fatalf("expected an error when the database is unreachable, got stats %+v", stats)
	}
}

func TestGetReportContextReturnsDatabaseErrors(t *testing.T) {
	useUnreachableDB(t)

	if ctx, err := GetReportContext(8); err == nil {
		t.Fatalf("expected an error when the database is unreachable, got %+v", ctx)
	}
}

func TestDashboardIncomeQuerySplitsMembershipSalesFromTheTotal(t *testing.T) {
	var scanned []map[string]any
	sql := dashboardIncomeQuery(dryRunDB(t), "2026-12-05", 8).Find(&scanned).Statement.SQL.String()

	for _, want := range []string{"SUM(p.monto_total)", "'venta'", "'visita'", "DATE(p.fecha_horaentra) = ?", "p.ubicacion_id_fk = ?", "FROM parkmovimientos as p"} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in: %s", want, sql)
		}
	}
}

func TestDashboardStatsJSONKeepsTheCurrentFieldsAndAddsTheMembershipOnes(t *testing.T) {
	raw, err := json.Marshal(DashboardStats{Total: 3, Activos: 1, Ingresos: 40, IngresosParqueo: 15, IngresosMembresias: 25, VisitasMembresia: 2})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]float64
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{"total": 3, "activos": 1, "ingresos": 40, "ingresos_parqueo": 15, "ingresos_membresias": 25, "visitas_membresia": 2}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s: expected %v, got %v", key, value, got[key])
		}
	}
}

func TestSplitIncomeKeepsTheTotalAndSeparatesMembershipSales(t *testing.T) {
	parking, memberships := splitIncome(40.10, 25)
	if parking != 15.10 || memberships != 25 {
		t.Fatalf("expected 15.10 and 25, got %v and %v", parking, memberships)
	}
}
