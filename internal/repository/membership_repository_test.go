package repository

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/parqueo/api/internal/membership"
)

func TestLockMembershipSelectsTheRowForUpdateWithinTheInstitution(t *testing.T) {
	var rows []membershipRow
	sql := lockMembership(dryRunDB(t), 1, 7).Scan(&rows).Statement.SQL.String()
	for _, want := range []string{"FROM parkmembresias", "id = ?", "institucion_id_fk = ?", "FOR UPDATE"} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in: %s", want, sql)
		}
	}
}

func TestMembershipConflictMapsLockAndUniqueKeyErrors(t *testing.T) {
	cases := []struct {
		err  error
		want error
	}{
		{&mysql.MySQLError{Number: 1213, Message: "Deadlock found"}, membership.ErrDeadlock},
		{&mysql.MySQLError{Number: 1062, Message: "Duplicate entry '1-9001' for key 'parkplanesmembresia.uq_planes_codigo'"}, membership.ErrPlanCode},
		// MySQL before 8.0.19 and MariaDB name only the key (review R3-001).
		{&mysql.MySQLError{Number: 1062, Message: "Duplicate entry '1-9001' for key 'uq_planes_codigo'"}, membership.ErrPlanCode},
		{&mysql.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}, membership.ErrBusy},
		{&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'x' for key 'parkmembresias.uq_membresias_placa'"}, membership.ErrPlateTaken},
		{&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'x' for key 'uq_membresias_placa'"}, membership.ErrPlateTaken},
		{&mysql.MySQLError{Number: 1062, Message: "Duplicate entry 'x' for key 'parkmembresias_placas.uq_placas_periodo'"}, membership.ErrPlateAlreadyChanged},
	}
	for _, c := range cases {
		if got := membershipConflict(c.err); !errors.Is(got, c.want) {
			t.Errorf("%v: expected %v, got %v", c.err, c.want, got)
		}
	}
	other := &mysql.MySQLError{Number: 1062, Message: "Duplicate entry for key 'PRIMARY'"}
	if got := membershipConflict(other); got != error(other) {
		t.Errorf("an unrelated duplicate key must pass through, got %v", got)
	}
	plain := errors.New("connection refused")
	if got := membershipConflict(plain); got != plain {
		t.Errorf("other errors must pass through, got %v", got)
	}
}

func TestPlanCreationReportsEveryLostLockAsBusy(t *testing.T) {
	for _, number := range []uint16{1213, 1205} {
		if got := planWriteConflict(&mysql.MySQLError{Number: number}); !errors.Is(got, membership.ErrBusy) {
			t.Errorf("MySQL error %d: expected ErrBusy, got %v", number, got)
		}
	}
	if got := planWriteConflict(membership.ErrRateCode); got != membership.ErrRateCode {
		t.Errorf("rule errors must pass through, got %v", got)
	}
}

func TestRowsQueryAggregatesOnlyTheInstitutionsPeriods(t *testing.T) {
	query, args := rowsQuery(3, "")
	derived := query[strings.Index(query, "JOIN (SELECT pe."):strings.Index(query, ") x ON")]
	if !strings.Contains(derived, "mm.institucion_id_fk = ?") || strings.Count(query, "?") != 2 || len(args) != 2 {
		t.Fatalf("the derived table must be filtered by institution: %s %v", query, args)
	}
	query, args = rowsQuery(3, "ABC")
	derived = query[strings.Index(query, "JOIN (SELECT pe."):strings.Index(query, ") x ON")]
	if !strings.Contains(derived, "mm.placa LIKE ?") || strings.Count(query, "?") != 4 || len(args) != 4 || args[1] != "%ABC%" || args[3] != "%ABC%" {
		t.Fatalf("the plate filter must reach the derived table too: %s %v", query, args)
	}
}

func TestParseDayReadsDateColumnsWithoutShiftingThem(t *testing.T) {
	d, err := parseDay("2026-12-31")
	if err != nil || d.Format("2006-01-02 15:04 MST") != "2026-12-31 00:00 UTC" {
		t.Fatalf("unexpected day %v %v", d, err)
	}
	if _, err := parseDay("garbage"); err == nil {
		t.Fatal("expected an error for a malformed date")
	}
}
