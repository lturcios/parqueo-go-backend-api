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
		{&mysql.MySQLError{Number: 1213, Message: "Deadlock found"}, membership.ErrBusy},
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

func TestParseDayReadsDateColumnsWithoutShiftingThem(t *testing.T) {
	d, err := parseDay("2026-12-31")
	if err != nil || d.Format("2006-01-02 15:04 MST") != "2026-12-31 00:00 UTC" {
		t.Fatalf("unexpected day %v %v", d, err)
	}
	if _, err := parseDay("garbage"); err == nil {
		t.Fatal("expected an error for a malformed date")
	}
}
