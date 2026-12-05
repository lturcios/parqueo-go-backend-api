package repository

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/parqueo/api/internal/rates"
)

func TestCurrentRatesQueryOnlyReadsCurrentRowsOfTheLocationInTierOrder(t *testing.T) {
	var rows []rateRow
	sql := currentRatesQuery(dryRunDB(t), 8).Find(&rows).Statement.SQL.String()
	for _, want := range []string{"FROM `parktarifas`", "ubicacion_id_fk = ?", "vigente = 1", "ORDER BY codigo_presup ASC, tiempo_minimo ASC"} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in: %s", want, sql)
		}
	}
}

func TestVersioningLocksAndRetiresOnlyTheCurrentCodeOfTheLocation(t *testing.T) {
	var ids []int
	lock := lockCurrentCode(dryRunDB(t), 8, 1002).Pluck("id", &ids).Statement.SQL.String()
	for _, want := range []string{"codigo_presup = ?", "ubicacion_id_fk = ?", "vigente = 1", "FOR UPDATE"} {
		if !strings.Contains(lock, want) {
			t.Errorf("expected %q in lock: %s", want, lock)
		}
	}

	stmt := retireCode(dryRunDB(t), 8, 1002).Statement
	sql := stmt.SQL.String()
	if columns := setColumns(t, sql, "parktarifas"); len(columns) != 1 || columns[0] != "vigente" {
		t.Fatalf("retire must only write vigente, got: %s", sql)
	}
	for _, want := range []string{"codigo_presup = ?", "ubicacion_id_fk = ?", "vigente = 1"} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in retire: %s", want, sql)
		}
	}
	if strings.Contains(sql, "DELETE") {
		t.Fatalf("rates must never be deleted: %s", sql)
	}
}

func TestInsertTiersWritesOneCurrentRowPerTierWithSharedFields(t *testing.T) {
	d := rates.Draft{Code: 1002, Description: "MOTO", Period: "H", Tolerance: 10, Tiers: []rates.Tier{{Min: 1, Max: 1, Price: 1}, {Min: 2, Max: 999, Price: 0.5}}}
	stmt := insertTiers(dryRunDB(t), 1, 8, d, time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)).Statement
	sql := stmt.SQL.String()

	for _, want := range []string{"INSERT INTO `parktarifas`", "`vigente`", "`vigencia`", "`iconfile`", "`referencia`", "`tiempo_tolerancia`", "`periodo`"} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in: %s", want, sql)
		}
	}
	if strings.Count(sql, "),(") != 1 {
		t.Errorf("expected two rows in one insert, got: %s", sql)
	}
	var sawDate, sawNilReference bool
	for _, v := range stmt.Vars {
		if v == "2026-12-04" {
			sawDate = true
		}
		if v == nil {
			sawNilReference = true
		}
	}
	if !sawDate || !sawNilReference {
		t.Errorf("expected vigencia 2026-12-04 and NULL referencia/iconfile, got %v", stmt.Vars)
	}
}

func TestOpenVehiclesQueryUsesTheOpenTicketRuleAndSkipsOtherIncome(t *testing.T) {
	var n int64
	sql := openVehiclesWithCode(dryRunDB(t), 8, 1002).Count(&n).Statement.SQL.String()
	for _, want := range []string{"ubicacion_id_fk = ?", "codigo_presup = ?", "fecha_horasale IS NULL", "fecha_horapago IS NULL", "fecha_hora_anula IS NULL", "LOWER(placa) <> 'otros'"} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in: %s", want, sql)
		}
	}
}

func TestGroupCodesSharesFirstTierFields(t *testing.T) {
	desc, ref := "MOTO", "Acuerdo"
	rows := []rateRow{
		{CodigoPresup: 1002, Descripcion: &desc, Referencia: &ref, Periodo: "D", TiempoTolerancia: 5, TiempoMinimo: 1, TiempoMaximo: 1, PrecioUnitario: 1},
		{CodigoPresup: 1002, Descripcion: &desc, Periodo: "D", TiempoTolerancia: 5, TiempoMinimo: 2, TiempoMaximo: 9, PrecioUnitario: 0.5},
		{CodigoPresup: 2000, Periodo: "H", TiempoMinimo: 1, TiempoMaximo: 1, PrecioUnitario: 3},
	}
	codes := groupCodes(rows)
	if len(codes) != 2 || len(codes[0].Tiers) != 2 || len(codes[1].Tiers) != 1 {
		t.Fatalf("unexpected grouping %+v", codes)
	}
	if codes[0].Description != "MOTO" || codes[0].Reference != "Acuerdo" || codes[0].Period != "D" || codes[0].Tolerance != 5 {
		t.Fatalf("unexpected shared fields %+v", codes[0])
	}
	if codes[1].Description != "" || codes[1].Reference != "" {
		t.Fatalf("NULL text must read as empty, got %+v", codes[1])
	}
}

func TestLockConflictsBecomeABusyRateError(t *testing.T) {
	for _, number := range []uint16{1213, 1205} {
		if err := rateLockConflict(&mysql.MySQLError{Number: number}); !errors.Is(err, rates.ErrBusy) {
			t.Errorf("MySQL error %d: expected ErrBusy, got %v", number, err)
		}
	}
	other := &mysql.MySQLError{Number: 1062}
	if err := rateLockConflict(other); err != other {
		t.Errorf("other errors must pass through, got %v", err)
	}
	if err := rateLockConflict(rates.ErrExists); err != rates.ErrExists {
		t.Errorf("rule errors must pass through, got %v", err)
	}
}
