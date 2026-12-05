package repository

import (
	"context"
	"errors"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/parqueo/api/internal/database"
	"github.com/parqueo/api/internal/domain/models"
	"github.com/parqueo/api/internal/usermgmt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func GetUserByEmail(email string) (*models.User, error) {
	var user models.User
	err := database.DB.Where("email = ?", email).First(&user).Error
	if err != nil {
		return nil, err
	}
	return &user, nil
}

// mysqlDuplicateEntry is the MySQL error number for a duplicate primary key.
const mysqlDuplicateEntry = 1062

// UserStore implements usermgmt.Store on parkusuarios.
type UserStore struct{}

type userRow struct {
	Email         string
	Nombre        string
	Password      string
	Rol           string
	Activo        bool
	InstitucionID int16 `gorm:"column:institucion_id_fk"`
	UbicacionID   uint  `gorm:"column:ubicacion_id_fk"`
	Ubicacion     *string
	LastTime      time.Time
}

func (r userRow) account() usermgmt.Account {
	a := usermgmt.Account{
		Email:         r.Email,
		Name:          r.Nombre,
		Role:          r.Rol,
		Active:        r.Activo,
		InstitutionID: r.InstitucionID,
		LocationID:    r.UbicacionID,
		LastTime:      r.LastTime,
		PasswordHash:  r.Password,
	}
	if r.Ubicacion != nil {
		a.LocationName = *r.Ubicacion
	}
	return a
}

const userSelect = "u.email, u.nombre, u.password, u.rol, u.activo, u.institucion_id_fk, u.ubicacion_id_fk, u.last_time, l.descripcion AS ubicacion"

func usersQuery(db *gorm.DB) *gorm.DB {
	return db.Table("parkusuarios AS u").
		Select(userSelect).
		Joins("LEFT JOIN parkubicaciones AS l ON l.id = u.ubicacion_id_fk")
}

func (UserStore) Get(ctx context.Context, email string) (usermgmt.Account, error) {
	var row userRow
	err := usersQuery(database.DB.WithContext(ctx)).Where("u.email = ?", email).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return usermgmt.Account{}, usermgmt.ErrNotFound
	}
	if err != nil {
		return usermgmt.Account{}, err
	}
	return row.account(), nil
}

func usersOfInstitution(db *gorm.DB, institutionID int16) *gorm.DB {
	return usersQuery(db).Where("u.institucion_id_fk = ?", institutionID).Order("u.nombre ASC, u.email ASC")
}

func (UserStore) List(ctx context.Context, institutionID int16) ([]usermgmt.Account, error) {
	var rows []userRow
	if err := usersOfInstitution(database.DB.WithContext(ctx), institutionID).Find(&rows).Error; err != nil {
		return nil, err
	}
	accounts := make([]usermgmt.Account, len(rows))
	for i, r := range rows {
		accounts[i] = r.account()
		accounts[i].PasswordHash = ""
	}
	return accounts, nil
}

func (UserStore) Locations(ctx context.Context, institutionID int16) ([]usermgmt.Location, error) {
	var rows []models.Location
	err := database.DB.WithContext(ctx).
		Where("institucion_id_fk = ?", institutionID).
		Order("descripcion ASC").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	locations := make([]usermgmt.Location, len(rows))
	for i, r := range rows {
		locations[i] = usermgmt.Location{ID: r.ID, Description: r.Descripcion}
	}
	return locations, nil
}

func userInsert(db *gorm.DB, a usermgmt.Account) *gorm.DB {
	return db.Table("parkusuarios").Create(map[string]any{
		"email":             a.Email,
		"nombre":            a.Name,
		"password":          a.PasswordHash,
		"rol":               a.Role,
		"activo":            a.Active,
		"institucion_id_fk": a.InstitutionID,
		"ubicacion_id_fk":   a.LocationID,
	})
}

func (UserStore) Create(ctx context.Context, a usermgmt.Account) error {
	err := userInsert(database.DB.WithContext(ctx), a).Error
	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) && myErr.Number == mysqlDuplicateEntry {
		return usermgmt.ErrDuplicate
	}
	return err
}

// lockActiveAdmins locks the institution's active admins. Every update takes this lock
// first, so two admins demoting each other at the same time cannot both pass the
// "at least one active admin" rule, and the lock order is always the same.
func lockActiveAdmins(tx *gorm.DB, institutionID int16) *gorm.DB {
	return tx.Table("parkusuarios").
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("institucion_id_fk = ? AND rol = ? AND activo = 1", institutionID, usermgmt.RoleAdmin).
		Order("email")
}

func lockUser(tx *gorm.DB, institutionID int16, email string) *gorm.DB {
	return usersQuery(tx).
		Clauses(clause.Locking{Strength: "UPDATE", Table: clause.Table{Name: "u"}}).
		Where("u.email = ? AND u.institucion_id_fk = ?", email, institutionID)
}

// userUpdate writes only the editable fields and keeps last_time, which records the
// user's last action in the app (the column has ON UPDATE CURRENT_TIMESTAMP).
func userUpdate(tx *gorm.DB, a usermgmt.Account) *gorm.DB {
	return tx.Table("parkusuarios").
		Where("email = ?", a.Email).
		Updates(map[string]any{
			"nombre":          a.Name,
			"ubicacion_id_fk": a.LocationID,
			"rol":             a.Role,
			"activo":          a.Active,
			"last_time":       gorm.Expr("last_time"),
		})
}

func (UserStore) Update(ctx context.Context, institutionID int16, email string, apply func(usermgmt.Account, int) (usermgmt.Account, error)) error {
	return database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var admins []string
		if err := lockActiveAdmins(tx, institutionID).Pluck("email", &admins).Error; err != nil {
			return err
		}
		var row userRow
		err := lockUser(tx, institutionID, email).Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return usermgmt.ErrNotFound
		}
		if err != nil {
			return err
		}
		next, err := apply(row.account(), len(admins))
		if err != nil {
			return err
		}
		next.Email = row.Email // the primary key never changes
		return userUpdate(tx, next).Error
	})
}

func passwordUpdate(db *gorm.DB, email, hash string) *gorm.DB {
	return db.Table("parkusuarios").
		Where("email = ?", email).
		Updates(map[string]any{"password": hash, "last_time": gorm.Expr("last_time")})
}

func (UserStore) SetPassword(ctx context.Context, email, hash string) error {
	result := passwordUpdate(database.DB.WithContext(ctx), email, hash)
	if result.Error != nil {
		return result.Error
	}
	// Without clientFoundRows, RowsAffected counts changed rows; a new bcrypt hash always
	// differs (random salt), so zero means the user does not exist.
	if result.RowsAffected == 0 {
		return usermgmt.ErrNotFound
	}
	return nil
}
