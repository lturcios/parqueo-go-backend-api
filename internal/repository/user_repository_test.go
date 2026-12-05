package repository

import (
	"strings"
	"testing"

	"github.com/parqueo/api/internal/usermgmt"
)

func setColumns(t *testing.T, sql, table string) []string {
	t.Helper()
	prefix := "UPDATE `" + table + "` SET "
	if !strings.HasPrefix(sql, prefix) {
		t.Fatalf("expected an UPDATE of %s, got: %s", table, sql)
	}
	set := sql[len(prefix):strings.Index(sql, " WHERE ")]
	var names []string
	for _, column := range strings.Split(set, ",") {
		names = append(names, strings.Trim(strings.TrimSpace(strings.SplitN(column, "=", 2)[0]), "`"))
	}
	return names
}

func TestUsersOfInstitutionNeverLeavesTheInstitution(t *testing.T) {
	var rows []userRow
	sql := usersOfInstitution(dryRunDB(t), 1).Find(&rows).Statement.SQL.String()

	for _, want := range []string{"FROM parkusuarios AS u", "LEFT JOIN parkubicaciones AS l ON l.id = u.ubicacion_id_fk", "u.institucion_id_fk = ?", "ORDER BY u.nombre ASC, u.email ASC"} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in: %s", want, sql)
		}
	}
}

func TestUpdateLocksAdminsThenTheUserOfTheInstitution(t *testing.T) {
	var admins []string
	adminsSQL := lockActiveAdmins(dryRunDB(t), 1).Pluck("email", &admins).Statement.SQL.String()
	for _, want := range []string{"institucion_id_fk = ?", "rol = ?", "activo = 1", "ORDER BY email", "FOR UPDATE"} {
		if !strings.Contains(adminsSQL, want) {
			t.Errorf("expected %q in admins lock: %s", want, adminsSQL)
		}
	}

	var row userRow
	userSQL := lockUser(dryRunDB(t), 1, "a@example.com").Take(&row).Statement.SQL.String()
	for _, want := range []string{"u.email = ?", "u.institucion_id_fk = ?", "FOR UPDATE OF `u`"} {
		if !strings.Contains(userSQL, want) {
			t.Errorf("expected %q in user lock: %s", want, userSQL)
		}
	}
}

func TestUserUpdateOnlyWritesEditableFieldsAndKeepsLastTime(t *testing.T) {
	stmt := userUpdate(dryRunDB(t), usermgmt.Account{Email: "a@example.com", Name: "A", Role: usermgmt.RoleOperator, LocationID: 9}).Statement
	sql := stmt.SQL.String()

	allowed := map[string]bool{"nombre": true, "ubicacion_id_fk": true, "rol": true, "activo": true, "last_time": true}
	columns := setColumns(t, sql, "parkusuarios")
	for _, c := range columns {
		if !allowed[c] {
			t.Errorf("unexpected column %q in: %s", c, sql)
		}
	}
	if len(columns) != len(allowed) {
		t.Errorf("expected %d columns, got: %s", len(allowed), sql)
	}
	if !strings.Contains(sql, "`last_time`=last_time") || !strings.Contains(sql, "WHERE email = ?") {
		t.Errorf("expected last_time kept and a filter by email, got: %s", sql)
	}
}

func TestPasswordUpdateOnlyWritesThePassword(t *testing.T) {
	sql := passwordUpdate(dryRunDB(t), "a@example.com", "$2a$10$hash").Statement.SQL.String()

	columns := setColumns(t, sql, "parkusuarios")
	if len(columns) != 2 || !strings.Contains(sql, "`password`=?") || !strings.Contains(sql, "`last_time`=last_time") {
		t.Errorf("expected only password and a kept last_time, got: %s", sql)
	}
	if !strings.Contains(sql, "WHERE email = ?") {
		t.Errorf("expected a filter by email, got: %s", sql)
	}
}

func TestUserInsertWritesRoleAndActiveExplicitly(t *testing.T) {
	sql := userInsert(dryRunDB(t), usermgmt.Account{Email: "a@example.com", Name: "A", Role: usermgmt.RoleOperator, Active: true, InstitutionID: 1, LocationID: 8, PasswordHash: "h"}).Statement.SQL.String()

	for _, want := range []string{"INSERT INTO `parkusuarios`", "`rol`", "`activo`", "`password`", "`institucion_id_fk`", "`ubicacion_id_fk`"} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected %q in: %s", want, sql)
		}
	}
	if strings.Contains(sql, "last_time") {
		t.Errorf("last_time must use the column default, got: %s", sql)
	}
}
