package repository

import (
	"context"
	"errors"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/parqueo/api/internal/database"
	"github.com/parqueo/api/internal/domain/models"
	"github.com/parqueo/api/internal/rates"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RateStore implements rates.Store on parktarifas. Rows are versioned, never updated in
// place: the app's API returns only vigente=1 rows, so a new version replaces the old one
// on the devices at their next sync.
type RateStore struct{}

func (RateStore) LocationInInstitution(ctx context.Context, locationID uint, institutionID int16) (bool, error) {
	var count int64
	err := database.DB.WithContext(ctx).Model(&models.Location{}).
		Where("id = ? AND institucion_id_fk = ?", locationID, institutionID).
		Count(&count).Error
	return count > 0, err
}

func currentRatesQuery(db *gorm.DB, locationID uint) *gorm.DB {
	return db.Where("ubicacion_id_fk = ? AND vigente = 1", locationID).
		Order("codigo_presup ASC, tiempo_minimo ASC")
}

func (RateStore) Current(ctx context.Context, locationID uint) ([]rates.Code, error) {
	var rows []rateRow
	if err := currentRatesQuery(database.DB.WithContext(ctx), locationID).Find(&rows).Error; err != nil {
		return nil, err
	}
	return groupCodes(rows), nil
}

// rateRow reads parktarifas with a nullable referencia.
type rateRow struct {
	CodigoPresup     int
	Descripcion      *string
	PrecioUnitario   float64
	TiempoMinimo     int
	TiempoMaximo     int
	TiempoTolerancia int
	Periodo          string
	Referencia       *string
	Vigencia         time.Time
	IconFile         *int `gorm:"column:iconfile"`
}

func (rateRow) TableName() string { return "parktarifas" }

// groupCodes turns tier rows sorted by code and minimum into codes. Shared fields come
// from the first tier.
func groupCodes(rows []rateRow) []rates.Code {
	var codes []rates.Code
	for _, r := range rows {
		if len(codes) == 0 || codes[len(codes)-1].Code != r.CodigoPresup {
			c := rates.Code{
				Code:      r.CodigoPresup,
				Period:    r.Periodo,
				Tolerance: r.TiempoTolerancia,
				IconFile:  r.IconFile,
				Vigencia:  r.Vigencia,
			}
			if r.Descripcion != nil {
				c.Description = *r.Descripcion
			}
			if r.Referencia != nil {
				c.Reference = *r.Referencia
			}
			codes = append(codes, c)
		}
		last := &codes[len(codes)-1]
		last.Tiers = append(last.Tiers, rates.Tier{Min: r.TiempoMinimo, Max: r.TiempoMaximo, Price: r.PrecioUnitario})
	}
	return codes
}

// lockCurrentCode locks the current tiers of a code at a location.
func lockCurrentCode(tx *gorm.DB, locationID uint, code int) *gorm.DB {
	return tx.Table("parktarifas").
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("codigo_presup = ? AND ubicacion_id_fk = ? AND vigente = 1", code, locationID)
}

// retireCode sets the current tiers of a code to vigente=0.
func retireCode(tx *gorm.DB, locationID uint, code int) *gorm.DB {
	return tx.Table("parktarifas").
		Where("codigo_presup = ? AND ubicacion_id_fk = ? AND vigente = 1", code, locationID).
		Update("vigente", 0)
}

// insertTiers writes one current row per tier, repeating the code's shared fields as the
// app expects.
func insertTiers(tx *gorm.DB, institutionID int16, locationID uint, d rates.Draft, vigencia time.Time) *gorm.DB {
	var reference any
	if d.Reference != "" {
		reference = d.Reference
	}
	var icon any
	if d.IconFile != nil {
		icon = *d.IconFile
	}
	rows := make([]map[string]any, len(d.Tiers))
	for i, t := range d.Tiers {
		rows[i] = map[string]any{
			"institucion_id_fk": institutionID,
			"codigo_presup":     d.Code,
			"descripcion":       d.Description,
			"precio_unitario":   t.Price,
			"tiempo_minimo":     t.Min,
			"tiempo_maximo":     t.Max,
			"tiempo_tolerancia": d.Tolerance,
			"periodo":           d.Period,
			"referencia":        reference,
			"vigencia":          vigencia.Format("2006-01-02"),
			"vigente":           1,
			"ubicacion_id_fk":   locationID,
			"iconfile":          icon,
		}
	}
	return tx.Table("parktarifas").Create(rows)
}

// MySQL errors of a transaction that lost a lock to a concurrent one.
const (
	mysqlLockWaitTimeout = 1205
	mysqlDeadlock        = 1213
)

// rateLockConflict reports a transaction rolled back by a concurrent change of the same
// rate (for example two admins creating the same code) as rates.ErrBusy.
func rateLockConflict(err error) error {
	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) && (myErr.Number == mysqlDeadlock || myErr.Number == mysqlLockWaitTimeout) {
		return rates.ErrBusy
	}
	return err
}

func lockedCurrentIDs(tx *gorm.DB, locationID uint, code int) ([]int, error) {
	var ids []int
	err := lockCurrentCode(tx, locationID, code).Pluck("id", &ids).Error
	return ids, err
}

// lockInstitutionCode takes the institution lock the plan creation takes too, then rejects
// a code a membership plan uses: the POS treats a plan code as a free exit, so a rate must
// never share it, and the check cannot race a concurrent plan creation.
func lockInstitutionCode(tx *gorm.DB, institutionID int16, code int) error {
	if err := lockInstitution(tx, institutionID); err != nil {
		return err
	}
	var plans int64
	if err := tx.Table("parkplanesmembresia").
		Where("institucion_id_fk = ? AND codigo_presup = ?", institutionID, code).
		Count(&plans).Error; err != nil {
		return err
	}
	if plans > 0 {
		return rates.ErrPlanCode
	}
	return nil
}

func (RateStore) Create(ctx context.Context, institutionID int16, locationID uint, d rates.Draft, vigencia time.Time) error {
	return rateLockConflict(database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockInstitutionCode(tx, institutionID, d.Code); err != nil {
			return err
		}
		ids, err := lockedCurrentIDs(tx, locationID, d.Code)
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			return rates.ErrExists
		}
		return insertTiers(tx, institutionID, locationID, d, vigencia).Error
	}))
}

func (RateStore) Replace(ctx context.Context, institutionID int16, locationID uint, d rates.Draft, vigencia time.Time) error {
	return rateLockConflict(database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockInstitutionCode(tx, institutionID, d.Code); err != nil {
			return err
		}
		ids, err := lockedCurrentIDs(tx, locationID, d.Code)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return rates.ErrNotFound
		}
		if err := retireCode(tx, locationID, d.Code).Error; err != nil {
			return err
		}
		return insertTiers(tx, institutionID, locationID, d, vigencia).Error
	}))
}

// openVehiclesWithCode counts vehicles still inside a location under a rate code, using
// the same "open" rule as the rate change ("otros" tickets are not vehicles).
func openVehiclesWithCode(db *gorm.DB, locationID uint, code int) *gorm.DB {
	return db.Table("parkmovimientos").
		Where("ubicacion_id_fk = ? AND codigo_presup = ?", locationID, code).
		Where("fecha_horasale IS NULL AND fecha_horapago IS NULL AND fecha_hora_anula IS NULL").
		Where("LOWER(placa) <> 'otros'")
}

func (RateStore) Deactivate(ctx context.Context, locationID uint, code int) error {
	return rateLockConflict(database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ids, err := lockedCurrentIDs(tx, locationID, code)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return rates.ErrNotFound
		}
		var open int64
		if err := openVehiclesWithCode(tx, locationID, code).Count(&open).Error; err != nil {
			return err
		}
		if open > 0 {
			return rates.ErrInUse
		}
		return retireCode(tx, locationID, code).Error
	}))
}
