package main

import (
	"log"
	"os"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/logger"
	"github.com/parqueo/api/internal/api/handlers"
	"github.com/parqueo/api/internal/api/middleware"
	"github.com/parqueo/api/internal/database"
	"github.com/parqueo/api/internal/membership"
	"github.com/parqueo/api/internal/rates"
	"github.com/parqueo/api/internal/repository"
	"github.com/parqueo/api/internal/usermgmt"
)

func main() {
	// Initialize Database
	database.ConnectDB()
	rateChanger := newRateChanger()
	users := usermgmt.NewService(repository.UserStore{})
	rateAdmin := rates.NewService(repository.RateStore{})
	memberships := membership.NewService(repository.MembershipStore{})

	app := fiber.New()

	// Middleware
	app.Use(logger.New())
	registerCORS(app)

	// Routes
	api := app.Group("/api")

	// Auth
	api.Post("/login", handlers.Login)

	// Protected Routes: a valid token of a user who may still use the web
	api.Use(middleware.AuthMiddleware(), middleware.WebAccount(users.Account))

	// Users
	handlers.RegisterUserRoutes(api, users)

	// Rate management (admins)
	handlers.RegisterRateAdminRoutes(api, rateAdmin)

	// Memberships: plans, list, courtesy extension and plate change (admins and supervisors
	// read; only admins change)
	handlers.RegisterMembershipRoutes(api, memberships)

	// Movements & Stats
	api.Get("/dashboard/stats", handlers.GetDashboardStats)
	api.Get("/dashboard/analytics", handlers.GetDashboardAnalytics)
	api.Get("/movements", handlers.GetMovements)
	api.Get("/reports/movements", handlers.GetMovementsReport)
	api.Patch("/movements/anular/:id", handlers.RegisterAnnulment)
	api.Patch("/movements/:pagoId/tarifa", handlers.ChangeRate(rateChanger))
	api.Get("/features", handlers.GetFeatures(rateChanger))
	api.Get("/rates", handlers.GetRates)
	api.Get("/rates/other", handlers.GetOtherRates)

	// Start Server
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Fatal(app.Listen(":" + port))
}
