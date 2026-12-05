package handlers

import (
	"math"

	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v4"
	"github.com/parqueo/api/internal/repository"
	"github.com/spf13/cast"
)

func GetDashboardStats(c *fiber.Ctx) error {
	user := c.Locals("user").(*jwt.Token)
	claims := user.Claims.(jwt.MapClaims)
	locationID := uint(claims["ubicacion_id"].(float64))

	stats, err := repository.GetDashboardStats(locationID)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": err.Error()})
	}

	return c.JSON(stats)
}

func GetDashboardAnalytics(c *fiber.Ctx) error {
	user := c.Locals("user").(*jwt.Token)
	claims := user.Claims.(jwt.MapClaims)
	locationID := uint(claims["ubicacion_id"].(float64))

	data, err := repository.GetDashboardAnalytics(locationID)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": err.Error()})
	}

	return c.JSON(data)
}

// getMovements is replaceable so tests need no database.
var getMovements = repository.GetMovements

// validMembershipFilter accepts the values of the optional membresia filter.
func validMembershipFilter(v string) bool {
	return v == "" || v == repository.MembershipVisits || v == repository.MembershipSales
}

func GetMovements(c *fiber.Ctx) error {
	user := c.Locals("user").(*jwt.Token)
	claims := user.Claims.(jwt.MapClaims)
	locationID := uint(claims["ubicacion_id"].(float64))

	page := cast.ToInt(c.Query("page", "1"))
	pageSize := cast.ToInt(c.Query("pageSize", "15"))

	filter := repository.MovementFilter{
		FechaInicio: c.Query("fecha_inicio"),
		FechaFin:    c.Query("fecha_fin"),
		Estado:      c.Query("estado"),
		Tipo:        c.Query("tipo", "normal"),
		TarifaID:    uint(cast.ToInt(c.Query("tarifa_id", "0"))),
		Proyeccion:  c.QueryBool("proyeccion"),
		Membresia:   c.Query("membresia"),
		UbicacionID: locationID,
	}

	if !validMembershipFilter(filter.Membresia) {
		return c.Status(400).JSON(fiber.Map{"error": "membresia must be visitas or ventas"})
	}

	result, err := getMovements(filter, page, pageSize)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": err.Error()})
	}

	return c.JSON(fiber.Map{
		"movements":      result.Movements,
		"total_count":    result.TotalCount,
		"total_ingresos": result.TotalIngresos,
		// total_ingresos keeps adding everything; these two split it.
		"total_ingresos_membresias": result.IngresosMembresias,
		"total_ingresos_parqueo":    math.Round((result.TotalIngresos-result.IngresosMembresias)*100) / 100,
		"page":                      page,
		"page_size":                 pageSize,
	})
}

func GetRates(c *fiber.Ctx) error {
	user := c.Locals("user").(*jwt.Token)
	claims := user.Claims.(jwt.MapClaims)
	locationID := uint(claims["ubicacion_id"].(float64))

	rates, err := repository.GetRatesByLocation(locationID)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": err.Error()})
	}

	return c.JSON(rates)
}

func GetOtherRates(c *fiber.Ctx) error {
	user := c.Locals("user").(*jwt.Token)
	claims := user.Claims.(jwt.MapClaims)
	locationID := uint(claims["ubicacion_id"].(float64))

	rates, err := repository.GetOtherIncomeRatesByLocation(locationID)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": err.Error()})
	}

	return c.JSON(rates)
}

func RegisterAnnulment(c *fiber.Ctx) error {
	user := c.Locals("user").(*jwt.Token)
	claims := user.Claims.(jwt.MapClaims)
	userEmail := claims["email"].(string)

	pagoID := c.Params("id")
	if pagoID == "" {
		return c.Status(400).JSON(fiber.Map{"error": "ID is required"})
	}

	movement, err := repository.RegisterAnnulment(pagoID, userEmail)
	if err != nil {
		return c.Status(500).JSON(fiber.Map{"error": err.Error()})
	}

	return c.JSON(movement)
}
