package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/parqueo/api/internal/database"
	"github.com/parqueo/api/internal/membership"
	"gorm.io/gorm"
)

// MySQL error of a duplicate key.
const mysqlDuplicateKey = 1062

// MembershipStore implements membership.Store on the tables of migrations/002_memberships.sql.
// Dates are read as text (DATE_FORMAT) and written as text so that the driver's time zone
// never shifts a calendar day, the same reason the Java API uses plain SQL.
type MembershipStore struct{}

var _ membership.Store = MembershipStore{}

const (
	dayFormat      = "'%Y-%m-%d'"
	dateTimeFormat = "'%Y-%m-%dT%H:%i:%s'"
)

// parseDay reads a yyyy-MM-dd text as a date at 00:00 UTC.
func parseDay(s string) (time.Time, error) { return time.Parse("2006-01-02", s) }

// lockWaitSeconds bounds how long membership transactions wait for a row lock, so a busy
// membership answers 409 in seconds instead of after the server default (50 s).
const lockWaitSeconds = 5

// membershipConflict maps the errors of a concurrent membership change: a deadlock victim is
// ErrDeadlock (the service retries it), a lock wait timeout is ErrBusy and each unique key
// has its own error.
func membershipConflict(err error) error {
	var myErr *mysql.MySQLError
	if !errors.As(err, &myErr) {
		return err
	}
	switch {
	case myErr.Number == mysqlDeadlock:
		return membership.ErrDeadlock
	case myErr.Number == mysqlLockWaitTimeout:
		return membership.ErrBusy
	case myErr.Number == mysqlDuplicateKey && strings.Contains(myErr.Message, "uq_planes_codigo"):
		return membership.ErrPlanCode
	case myErr.Number == mysqlDuplicateKey && strings.Contains(myErr.Message, "uq_membresias_placa"):
		return membership.ErrPlateTaken
	case myErr.Number == mysqlDuplicateKey && strings.Contains(myErr.Message, "uq_placas_periodo"):
		return membership.ErrPlateAlreadyChanged
	}
	return err
}

type planRow struct {
	ID            int   `gorm:"primaryKey"`
	InstitucionID int16 `gorm:"column:institucion_id_fk"`
	CodigoPresup  int
	Descripcion   string
	Duracion      int
	Unidad        string
	Precio        float64
	Vigente       bool
}

func (planRow) TableName() string { return "parkplanesmembresia" }

func (r planRow) plan() membership.Plan {
	return membership.Plan{ID: r.ID, Code: r.CodigoPresup, Description: r.Descripcion, Duration: r.Duracion, Unit: r.Unidad, Price: r.Precio, Active: r.Vigente}
}

func (MembershipStore) Plans(ctx context.Context, institutionID int16) ([]membership.Plan, error) {
	var rows []planRow
	err := database.DB.WithContext(ctx).
		Where("institucion_id_fk = ?", institutionID).
		Order("descripcion ASC, id ASC").
		Find(&rows).Error
	plans := make([]membership.Plan, len(rows))
	for i, r := range rows {
		plans[i] = r.plan()
	}
	return plans, err
}

// lockInstitution serializes the writers of budget codes (plan and rate creation) of one
// institution: the code check and the write that follows run under this row lock, always
// taken first, so two concurrent writers of one code cannot both pass the check.
func lockInstitution(tx *gorm.DB, institutionID int16) error {
	var ids []int
	return tx.Raw("SELECT id FROM instituciones WHERE id = ? FOR UPDATE", institutionID).Scan(&ids).Error
}

// codeConflict checks the budget code against the rates and the plans of the institution.
func codeConflict(db *gorm.DB, institutionID int16, code int) error {
	var rates int64
	if err := db.Table("parktarifas").Where("institucion_id_fk = ? AND codigo_presup = ?", institutionID, code).Count(&rates).Error; err != nil {
		return err
	}
	if rates > 0 {
		return membership.ErrRateCode
	}
	var plans int64
	if err := db.Table("parkplanesmembresia").
		Where("institucion_id_fk = ? AND codigo_presup = ?", institutionID, code).
		Count(&plans).Error; err != nil {
		return err
	}
	if plans > 0 {
		return membership.ErrPlanCode
	}
	return nil
}

// insertPlan inserts a plan row of the institution.
func insertPlan(tx *gorm.DB, institutionID int16, p membership.Plan) (planRow, error) {
	row := planRow{InstitucionID: institutionID, CodigoPresup: p.Code, Descripcion: p.Description, Duracion: p.Duration, Unidad: p.Unit, Precio: p.Price, Vigente: p.Active}
	return row, tx.Create(&row).Error
}

// planWriteConflict maps the errors of a plan creation; every lost lock is a plain ErrBusy
// because nothing retries it.
func planWriteConflict(err error) error {
	err = membershipConflict(err)
	if errors.Is(err, membership.ErrDeadlock) {
		return membership.ErrBusy
	}
	return err
}

func (MembershipStore) CreatePlan(ctx context.Context, institutionID int16, p membership.Plan) (membership.Plan, error) {
	var created membership.Plan
	// The institution lock waits at most lockWaitSeconds too (review R3-002).
	err := planWriteConflict(withBoundedLockWait(ctx, func(conn *gorm.DB) error {
		return conn.Transaction(func(tx *gorm.DB) error {
			if err := lockInstitution(tx, institutionID); err != nil {
				return err
			}
			if err := codeConflict(tx, institutionID, p.Code); err != nil {
				return err
			}
			row, err := insertPlan(tx, institutionID, p)
			created = row.plan()
			return err
		})
	}))
	if err != nil {
		return membership.Plan{}, err
	}
	return created, nil
}

func (MembershipStore) UpdatePlan(ctx context.Context, institutionID int16, p membership.Plan) error {
	return database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var found int64
		if err := tx.Table("parkplanesmembresia").Where("id = ? AND institucion_id_fk = ?", p.ID, institutionID).Count(&found).Error; err != nil {
			return err
		}
		if found == 0 {
			return membership.ErrPlanNotFound
		}
		// MySQL reports an unchanged row as 0 rows affected, so existence is checked above.
		return tx.Table("parkplanesmembresia").
			Where("id = ? AND institucion_id_fk = ?", p.ID, institutionID).
			Updates(map[string]any{
				"descripcion": p.Description,
				"duracion":    p.Duration,
				"unidad":      p.Unit,
				"precio":      p.Price,
				"vigente":     p.Active,
			}).Error
	})
}

type membershipRow struct {
	ID    int
	Placa string
}

// rowsSelect lists memberships with the latest end of their periods and the plan of the
// latest paid period (a courtesy period has no plan).
// The aggregate only reads the periods of the institution's memberships (and of the plate
// filter), never every institution's.
const rowsSelect = "SELECT m.id, m.placa, DATE_FORMAT(x.fin, " + dayFormat + ") AS fin," +
	" COALESCE((SELECT pl.descripcion FROM parkmembresias_periodos pp" +
	" JOIN parkplanesmembresia pl ON pl.id = pp.plan_id_fk" +
	" WHERE pp.membresia_id_fk = m.id AND pp.tipo <> 'cortesia'" +
	" ORDER BY pp.fin DESC, pp.inicio DESC LIMIT 1), '') AS plan_descripcion" +
	" FROM parkmembresias m" +
	" JOIN (SELECT pe.membresia_id_fk, MAX(pe.fin) AS fin FROM parkmembresias_periodos pe" +
	" JOIN parkmembresias mm ON mm.id = pe.membresia_id_fk WHERE mm.institucion_id_fk = ?{mm}" +
	" GROUP BY pe.membresia_id_fk) x ON x.membresia_id_fk = m.id" +
	" WHERE m.institucion_id_fk = ?{m}"

// rowsQuery builds the list query of an institution, filtered by plate when it is not empty.
func rowsQuery(institutionID int16, plate string) (string, []any) {
	filter := strings.NewReplacer("{mm}", "", "{m}", "")
	args := []any{institutionID, institutionID}
	if plate != "" {
		like := "%" + plate + "%"
		filter = strings.NewReplacer("{mm}", " AND mm.placa LIKE ?", "{m}", " AND m.placa LIKE ?")
		args = []any{institutionID, like, institutionID, like}
	}
	return filter.Replace(rowsSelect), args
}

func (MembershipStore) Rows(ctx context.Context, institutionID int16, plate string) ([]membership.Row, error) {
	query, args := rowsQuery(institutionID, plate)
	var found []struct {
		ID              int
		Placa           string
		Fin             string
		PlanDescripcion string
	}
	if err := database.DB.WithContext(ctx).Raw(query, args...).Scan(&found).Error; err != nil {
		return nil, err
	}
	rows := make([]membership.Row, len(found))
	for i, f := range found {
		end, err := parseDay(f.Fin)
		if err != nil {
			return nil, err
		}
		rows[i] = membership.Row{ID: f.ID, Plate: f.Placa, End: end, PlanDescription: f.PlanDescripcion}
	}
	return rows, nil
}

const periodsSelect = "SELECT pp.id, pp.tipo, pp.plan_id_fk AS plan_id, COALESCE(pl.descripcion, '') AS plan_descripcion," +
	" DATE_FORMAT(pp.inicio, " + dayFormat + ") AS inicio, DATE_FORMAT(pp.fin, " + dayFormat + ") AS fin," +
	" pp.monto, COALESCE(pp.motivo, '') AS motivo, pp.usuario," +
	" DATE_FORMAT(pp.fecha_hora_venta, " + dateTimeFormat + ") AS fecha_hora_venta," +
	" pp.ubicacion_id_fk AS ubicacion_id, COALESCE(u.descripcion, '') AS ubicacion" +
	" FROM parkmembresias_periodos pp" +
	" LEFT JOIN parkplanesmembresia pl ON pl.id = pp.plan_id_fk" +
	" LEFT JOIN parkubicaciones u ON u.id = pp.ubicacion_id_fk" +
	" WHERE pp.membresia_id_fk = ? ORDER BY pp.inicio ASC, pp.fin ASC, pp.creado ASC"

const platesSelect = "SELECT periodo_id_fk AS periodo_id, placa_anterior, placa_nueva, observaciones, usuario," +
	" DATE_FORMAT(fecha_hora, " + dateTimeFormat + ") AS fecha_hora" +
	" FROM parkmembresias_placas WHERE membresia_id_fk = ? ORDER BY fecha_hora ASC, id ASC"

// loadDetail reads the periods and plate history of a membership on db (a transaction when
// the row is locked).
func loadDetail(db *gorm.DB, id int, plate string) (membership.Detail, error) {
	var periods []struct {
		ID              string
		Tipo            string
		PlanID          *int
		PlanDescripcion string
		Inicio          string
		Fin             string
		Monto           float64
		Motivo          string
		Usuario         string
		FechaHoraVenta  string
		UbicacionID     *uint
		Ubicacion       string
	}
	if err := db.Raw(periodsSelect, id).Scan(&periods).Error; err != nil {
		return membership.Detail{}, err
	}
	d := membership.Detail{ID: id, Plate: plate, Periods: make([]membership.Period, len(periods)), Plates: []membership.PlateRecord{}}
	for i, p := range periods {
		start, err := parseDay(p.Inicio)
		if err != nil {
			return membership.Detail{}, err
		}
		end, err := parseDay(p.Fin)
		if err != nil {
			return membership.Detail{}, err
		}
		d.Periods[i] = membership.Period{
			ID: p.ID, Type: p.Tipo, PlanID: p.PlanID, PlanDescription: p.PlanDescripcion, Start: start, End: end,
			Amount: p.Monto, Reason: p.Motivo, User: p.Usuario, SoldAt: p.FechaHoraVenta, LocationID: p.UbicacionID, Location: p.Ubicacion,
		}
	}
	var plates []struct {
		PeriodoID     string
		PlacaAnterior string
		PlacaNueva    string
		Observaciones string
		Usuario       string
		FechaHora     string
	}
	if err := db.Raw(platesSelect, id).Scan(&plates).Error; err != nil {
		return membership.Detail{}, err
	}
	for _, p := range plates {
		d.Plates = append(d.Plates, membership.PlateRecord{
			PeriodID: p.PeriodoID, PreviousPlate: p.PlacaAnterior, NewPlate: p.PlacaNueva,
			Observations: p.Observaciones, User: p.Usuario, At: p.FechaHora,
		})
	}
	return d, nil
}

func (MembershipStore) Detail(ctx context.Context, institutionID int16, id int) (membership.Detail, error) {
	db := database.DB.WithContext(ctx)
	var rows []membershipRow
	if err := db.Raw("SELECT id, placa FROM parkmembresias WHERE id = ? AND institucion_id_fk = ?", id, institutionID).Scan(&rows).Error; err != nil {
		return membership.Detail{}, err
	}
	if len(rows) == 0 {
		return membership.Detail{}, membership.ErrNotFound
	}
	return loadDetail(db, id, rows[0].Placa)
}

// lockMembership selects the membership row of an institution FOR UPDATE.
func lockMembership(db *gorm.DB, institutionID int16, id int) *gorm.DB {
	return db.Raw("SELECT id, placa FROM parkmembresias WHERE id = ? AND institucion_id_fk = ? FOR UPDATE", id, institutionID)
}

// Locked runs fn in one transaction holding the membership row. The lock is the first
// statement, so every later read sees what concurrent sales committed before it.
func (MembershipStore) Locked(ctx context.Context, institutionID int16, id int, fn func(membership.Locked) error) error {
	return membershipConflict(withBoundedLockWait(ctx, func(conn *gorm.DB) error {
		return conn.Transaction(func(tx *gorm.DB) error {
			var rows []membershipRow
			if err := lockMembership(tx, institutionID, id).Scan(&rows).Error; err != nil {
				return err
			}
			if len(rows) == 0 {
				return membership.ErrNotFound
			}
			return fn(&lockedMembership{tx: tx, institutionID: institutionID, id: id, plate: rows[0].Placa})
		})
	}))
}

// withBoundedLockWait runs fn on one dedicated connection whose lock wait timeout is
// lockWaitSeconds. The session variable is restored before the connection returns to the
// pool, so it never leaks to other requests.
func withBoundedLockWait(ctx context.Context, fn func(conn *gorm.DB) error) error {
	return database.DB.WithContext(ctx).Connection(func(conn *gorm.DB) error {
		if err := conn.Exec(fmt.Sprintf("SET SESSION innodb_lock_wait_timeout = %d", lockWaitSeconds)).Error; err != nil {
			return err
		}
		defer func() {
			if err := conn.WithContext(context.Background()).Exec("SET SESSION innodb_lock_wait_timeout = DEFAULT").Error; err != nil {
				// Never hand a connection with the short wait back to the pool: other transactions
				// (rate admin, sales) would inherit it. driver.ErrBadConn makes database/sql close it.
				log.Printf("memberships: could not reset the lock wait, closing the connection: %v", err)
				if c, ok := conn.Statement.ConnPool.(*sql.Conn); ok {
					_ = c.Raw(func(any) error { return driver.ErrBadConn })
				}
			}
		}()
		return fn(conn)
	})
}

type lockedMembership struct {
	tx            *gorm.DB
	institutionID int16
	id            int
	plate         string
}

func (l *lockedMembership) Detail(ctx context.Context) (membership.Detail, error) {
	return loadDetail(l.tx, l.id, l.plate)
}

func (l *lockedMembership) PlateTaken(ctx context.Context, plate string) (bool, error) {
	var count int64
	err := l.tx.Table("parkmembresias").Where("institucion_id_fk = ? AND placa = ? AND id <> ?", l.institutionID, plate, l.id).Count(&count).Error
	return count > 0, err
}

func (l *lockedMembership) AddCourtesy(ctx context.Context, c membership.Courtesy) error {
	return l.tx.Exec(
		"INSERT INTO parkmembresias_periodos (id, membresia_id_fk, tipo, plan_id_fk, inicio, fin, monto, motivo, ubicacion_id_fk, usuario, fecha_hora_venta)"+
			" VALUES (?, ?, 'cortesia', NULL, ?, ?, 0, ?, NULL, ?, ?)",
		c.ID, l.id, c.Start.Format("2006-01-02"), c.End.Format("2006-01-02"), c.Reason, c.User, c.SoldAt).Error
}

func (l *lockedMembership) ChangePlate(ctx context.Context, c membership.PlateChange) error {
	if err := l.tx.Exec("UPDATE parkmembresias SET placa = ? WHERE id = ?", c.Next, l.id).Error; err != nil {
		return err
	}
	return l.tx.Exec(
		"INSERT INTO parkmembresias_placas (membresia_id_fk, periodo_id_fk, placa_anterior, placa_nueva, observaciones, usuario, fecha_hora)"+
			" VALUES (?, ?, ?, ?, ?, ?, ?)",
		l.id, c.PeriodID, c.Previous, c.Next, c.Observations, c.User, c.At).Error
}
