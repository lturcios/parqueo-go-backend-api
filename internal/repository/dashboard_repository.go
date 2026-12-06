package repository

import (
	"math"
	"time"

	"github.com/parqueo/api/internal/database"
	"github.com/parqueo/api/internal/domain/models"
	"gorm.io/gorm"
)

// DashboardStats keeps its original fields: Ingresos is still the total of every movement of
// the day, so the current panel shows the same figure. The membership fields split it.
type DashboardStats struct {
	Total    int64   `json:"total"`
	Activos  int64   `json:"activos"`
	Ingresos float64 `json:"ingresos"`
	// IngresosParqueo is Ingresos without membership sales.
	IngresosParqueo float64 `json:"ingresos_parqueo"`
	// IngresosMembresias is the income of membership sales (plan-coded tickets with an amount).
	IngresosMembresias float64 `json:"ingresos_membresias"`
	// VisitasMembresia counts today's $0 membership visits.
	VisitasMembresia int64 `json:"visitas_membresia"`
}

// dashboardIncomeQuery selects, for the movements that entered on a day, their total amount,
// the amount of membership sales and the number of membership visits.
func dashboardIncomeQuery(db *gorm.DB, day string, locationID uint) *gorm.DB {
	return db.Table("parkmovimientos as p").
		Select("IFNULL(SUM(p.monto_total), 0) AS total,"+
			" IFNULL(SUM(CASE WHEN "+membershipKindSQL+" = 'venta' THEN p.monto_total ELSE 0 END), 0) AS membresias,"+
			" COUNT(CASE WHEN "+membershipKindSQL+" = 'visita' THEN 1 END) AS visitas").
		Where("DATE(p.fecha_horaentra) = ? AND p.ubicacion_id_fk = ?", day, locationID)
}

// splitIncome separates membership sales from the total, rounded to cents.
func splitIncome(total, memberships float64) (parking, membershipsOut float64) {
	return math.Round((total-memberships)*100) / 100, math.Round(memberships*100) / 100
}

type AnalyticsData struct {
	Hour     int     `json:"hour"`
	Count    int64   `json:"count"`
	Ingresos float64 `json:"ingresos"`
}

func GetDashboardStats(locationID uint) (DashboardStats, error) {
	var stats DashboardStats
	today := time.Now().Format("2006-01-02")

	// Total movements
	if err := database.DB.Model(&models.Movement{}).
		Where("DATE(fecha_horaentra) = ? AND ubicacion_id_fk = ?", today, locationID).
		Count(&stats.Total).Error; err != nil {
		return DashboardStats{}, err
	}

	// Active vehicles
	if err := database.DB.Model(&models.Movement{}).
		Where("DATE(fecha_horaentra) = ? AND ubicacion_id_fk = ? AND fecha_horasale IS NULL", today, locationID).
		Count(&stats.Activos).Error; err != nil {
		return DashboardStats{}, err
	}

	// Total revenue, split into parking and membership sales
	var income struct {
		Total      float64
		Membresias float64
		Visitas    int64
	}
	if err := dashboardIncomeQuery(database.DB, today, locationID).Scan(&income).Error; err != nil {
		return DashboardStats{}, err
	}
	stats.Ingresos = income.Total
	stats.IngresosParqueo, stats.IngresosMembresias = splitIncome(income.Total, income.Membresias)
	stats.VisitasMembresia = income.Visitas

	return stats, nil
}

func GetDashboardAnalytics(locationID uint) ([]AnalyticsData, error) {
	results := []AnalyticsData{}
	today := time.Now().Format("2006-01-02")

	err := database.DB.Raw(`
		SELECT 
			HOUR(fecha_horaentra) as hour, 
			COUNT(*) as count, 
			SUM(monto_total) as ingresos 
		FROM parkmovimientos 
		WHERE DATE(fecha_horaentra) = ? AND ubicacion_id_fk = ?
		GROUP BY hour 
		ORDER BY hour ASC`, today, locationID).Scan(&results).Error

	return results, err
}
