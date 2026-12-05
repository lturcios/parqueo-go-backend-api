package repository

import (
	"context"
	"time"

	"github.com/parqueo/api/internal/database"
	"github.com/parqueo/api/internal/domain/models"
	"github.com/parqueo/api/internal/ratechange"
	"github.com/parqueo/api/internal/rates"
	"gorm.io/gorm"
)

func GetMovementByID(pagoID string) (*models.Movement, error) {
	var movement models.Movement
	err := database.DB.Where("pago_id = ?", pagoID).First(&movement).Error
	if err != nil {
		return nil, err
	}
	return &movement, nil
}

// CalculateOwedAmount returns the amount owed if the vehicle left now and the minutes elapsed.
// A rate without configured tiers owes nothing; a failed rate lookup returns its error.
func CalculateOwedAmount(entryTime time.Time, budgetCode int, locationID uint) (float64, uint, error) {
	tiers, err := GetRatesForCalculation(budgetCode, locationID)
	if err != nil {
		return 0, 0, err
	}
	amount, minutes := owedAmount(tiers, entryTime, time.Now())
	return amount, minutes, nil
}

// owedAmount applies the rate rules to the current tiers of a code, sorted by tiempo_minimo.
func owedAmount(tiers []models.Rate, entry, exit time.Time) (float64, uint) {
	minutes := rates.ElapsedMinutes(entry, exit)
	return ratePlan(tiers).Amount(minutes), uint(minutes)
}

// ratePlan builds the plan of a rate code from its tier rows. Period and tolerance belong
// to the whole code; they are read from its first tier.
func ratePlan(tiers []models.Rate) rates.Plan {
	if len(tiers) == 0 {
		return rates.Plan{}
	}
	plan := rates.Plan{Period: tiers[0].Periodo, Tolerance: tiers[0].TiempoTolerancia}
	for _, t := range tiers {
		plan.Tiers = append(plan.Tiers, rates.Tier{Min: t.TiempoMinimo, Max: t.TiempoMaximo, Price: t.PrecioUnitario})
	}
	return plan
}

func RegisterAnnulment(pagoID string, userEmail string) (*models.Movement, error) {
	movement, err := GetMovementByID(pagoID)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	obs := "TICKET ANULADO"
	
	movement.FechaHoraSale = &now
	movement.FechaHoraAnula = &now
	movement.UsuarioSalida = &userEmail
	movement.MontoTotal = 0
	movement.Observaciones = &obs

	err = database.DB.Save(movement).Error
	return movement, err
}

type MovementFilter struct {
	FechaInicio string
	FechaFin    string
	Estado      string
	UbicacionID uint
	Tipo        string // "normal" u "otros"
	TarifaID    uint   // Filtro específico para otros ingresos
	Proyeccion  bool   // With Estado "todos", project the owed amount of open movements
	Membresia   string // MembershipVisits or MembershipSales: only that kind of membership movement
}

// Values of MovementFilter.Membresia.
const (
	MembershipVisits = "visitas"
	MembershipSales  = "ventas"
)

// planOfMovement selects the membership plans of the institution of a movement's location
// that have the movement's budget code. A plan code is never a rate code (the web rejects
// that), so a movement with one is a membership movement. Subqueries instead of joins keep
// one row per movement.
const planOfMovement = "parkplanesmembresia pl WHERE pl.codigo_presup = p.codigo_presup" +
	" AND pl.institucion_id_fk = (SELECT pu.institucion_id_fk FROM parkubicaciones pu WHERE pu.id = p.ubicacion_id_fk)"

// membershipKindSQL classifies a movement: "venta" for a plan-coded purchase ticket (it charged
// money, or a period was paid with its pagoId, as the ticket of a free plan is), "visita" for any
// other plan-coded one, and empty for any other or an annulled one.
const membershipKindSQL = "CASE WHEN p.fecha_hora_anula IS NOT NULL THEN ''" +
	" WHEN NOT EXISTS (SELECT 1 FROM " + planOfMovement + ") THEN ''" +
	" WHEN p.monto_total > 0 OR EXISTS (SELECT 1 FROM parkmembresias_periodos mp WHERE mp.pago_id = p.pago_id) THEN 'venta' ELSE 'visita' END"

// applyPlanDescriptions names plan-coded movements after their plan when no rate matches.
func applyPlanDescriptions(movements []models.Movement) {
	for i := range movements {
		if movements[i].TarifaDescripcion == "" {
			movements[i].TarifaDescripcion = movements[i].PlanDescripcion
		}
	}
}

// movementsSelect picks one rate description per movement. A codigo_presup can have
// several tiers (rows in parktarifas), so joining the table would duplicate movements;
// the current (vigente) rate and its first tier win.
const movementsSelect = "p.*, (SELECT pt.descripcion FROM parktarifas pt" +
	" WHERE pt.codigo_presup = p.codigo_presup AND pt.ubicacion_id_fk = p.ubicacion_id_fk" +
	" ORDER BY pt.vigente DESC, pt.tiempo_minimo ASC LIMIT 1) AS tarifa_descripcion," +
	" (SELECT pl.descripcion FROM " + planOfMovement + " ORDER BY pl.vigente DESC, pl.id ASC LIMIT 1) AS plan_descripcion," +
	" " + membershipKindSQL + " AS membresia"

// movementsQuery builds the filtered base query shared by the count, the revenue sum and the page.
func movementsQuery(db *gorm.DB, filter MovementFilter) *gorm.DB {
	tx := db.Table("parkmovimientos as p").
		Where("p.ubicacion_id_fk = ?", filter.UbicacionID)

	// Filtrar por tipo (normal vs otros)
	if filter.Tipo == "otros" {
		tx = tx.Where("LOWER(p.placa) = ?", "otros")
		if filter.TarifaID > 0 {
			tx = tx.Where("p.codigo_presup = ?", filter.TarifaID)
		}
	} else {
		tx = tx.Where("LOWER(p.placa) != ?", "otros")
	}

	if filter.FechaInicio != "" && filter.FechaFin != "" {
		if filter.FechaInicio == filter.FechaFin {
			tx = tx.Where("DATE(p.fecha_horaentra) = ?", filter.FechaInicio)
		} else {
			tx = tx.Where("DATE(p.fecha_horaentra) BETWEEN ? AND ?", filter.FechaInicio, filter.FechaFin)
		}
	}

	switch filter.Estado {
	case "activos":
		tx = tx.Where("p.fecha_horasale IS NULL")
	case "cerrados":
		tx = tx.Where("p.fecha_horasale IS NOT NULL")
	}

	switch filter.Membresia {
	case MembershipVisits:
		tx = tx.Where(membershipKindSQL+" = ?", "visita")
	case MembershipSales:
		tx = tx.Where(membershipKindSQL+" = ?", "venta")
	}

	return tx
}

// MovementPage is one page of movements with the totals of the whole filtered list.
type MovementPage struct {
	Movements []models.Movement
	// TotalCount counts every movement of the filter, not only the page.
	TotalCount int64
	// TotalIngresos adds the stored amount of every movement of the filter: parking and
	// membership sales together, as it always did.
	TotalIngresos float64
	// IngresosMembresias is the part of TotalIngresos that comes from membership sales.
	IngresosMembresias float64
}

func GetMovements(filter MovementFilter, page int, pageSize int) (MovementPage, error) {
	movements := []models.Movement{}
	var totalCount int64
	var totalIngresos, ingresosMembresias float64

	// 1. Construir la consulta base con los filtros comunes
	tx := movementsQuery(database.DB, filter)

	// 2. Ejecutar conteo total usando una sesión independiente
	if err := tx.Session(&gorm.Session{}).Count(&totalCount).Error; err != nil {
		return MovementPage{}, err
	}

	// 3. Calcular ingresos totales usando una sesión independiente
	if err := tx.Session(&gorm.Session{}).Select(incomeSelect).Row().Scan(&totalIngresos, &ingresosMembresias); err != nil {
		return MovementPage{}, err
	}

	// 4. Obtener registros paginados usando una sesión independiente
	offset := (page - 1) * pageSize
	err := tx.Session(&gorm.Session{}).
		Select(movementsSelect).
		Order("p.fecha_horaentra DESC").
		Offset(offset).
		Limit(pageSize).
		Scan(&movements).Error

	if err != nil {
		return MovementPage{}, err
	}

	applyPlanDescriptions(movements)
	if err := projectOwedAmounts(movements, filter, CalculateOwedAmount); err != nil {
		return MovementPage{}, err
	}

	return MovementPage{Movements: movements, TotalCount: totalCount, TotalIngresos: totalIngresos, IngresosMembresias: ingresosMembresias}, nil
}

// incomeSelect sums the stored amounts of the filtered movements and, apart, the ones of
// membership sales.
const incomeSelect = "IFNULL(SUM(p.monto_total), 0)," +
	" IFNULL(SUM(CASE WHEN " + membershipKindSQL + " = 'venta' THEN p.monto_total ELSE 0 END), 0)"

type owedAmountCalculator func(entryTime time.Time, budgetCode int, locationID uint) (float64, uint, error)

// projectOwedAmounts replaces monto_total of open movements (no exit yet) with the amount
// owed if the vehicle left now. The "activos" filter always projects; "todos" projects only
// when requested. Closed or annulled movements keep the amount stored by the app.
// A failed rate lookup aborts the projection instead of showing $0 as if nothing were owed.
func projectOwedAmounts(movements []models.Movement, filter MovementFilter, calculate owedAmountCalculator) error {
	projectAll := filter.Proyeccion && filter.Estado != "cerrados"
	if filter.Estado != "activos" && !projectAll {
		return nil
	}
	for i := range movements {
		if movements[i].FechaHoraSale != nil || movements[i].Membresia != "" {
			continue // a membership ticket projects nothing: its exit costs $0
		}
		monto, _, err := calculate(movements[i].FechaHoraEntra, int(movements[i].CodigoPresup), movements[i].UbicacionID)
		if err != nil {
			return err
		}
		movements[i].MontoTotal = monto
	}
	return nil
}

// MovementMirror implements ratechange.Mirror on parkmovimientos.
type MovementMirror struct{}

// rateChangeUpdate writes the three rate-change fields to the movement while it is still open.
// fecha_hora_update refreshes on its own (ON UPDATE CURRENT_TIMESTAMP).
func rateChangeUpdate(db *gorm.DB, locationID uint, pagoID string, change ratechange.Change) *gorm.DB {
	return db.Table("parkmovimientos").
		Where("pago_id = ? AND ubicacion_id_fk = ?", pagoID, locationID).
		Where("fecha_horasale IS NULL AND fecha_horapago IS NULL AND fecha_hora_anula IS NULL").
		Updates(map[string]any{
			"codigo_presup":   change.RateCode,
			"precio_unitario": change.UnitPrice,
			"observaciones":   change.Observations,
		})
}

// ApplyRateChange copies a rate change to MySQL; updated is false when no open movement matched.
// The request context bounds the query, so a stalled connection cannot hold the request.
func (MovementMirror) ApplyRateChange(ctx context.Context, locationID uint, pagoID string, change ratechange.Change) (bool, error) {
	result := rateChangeUpdate(database.DB.WithContext(ctx), locationID, pagoID, change)
	return result.RowsAffected > 0, result.Error
}
