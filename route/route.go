package route

import (
	"github.com/gofiber/fiber/v2"

	"github.com/viesloxy/ngawimusical-backend/app/service"
	"github.com/viesloxy/ngawimusical-backend/middleware"
)

// Register mendaftarkan seluruh endpoint HTTP.
// Service auth, event, dan booking mendaftarkan route masing-masing.
func Register(
	app *fiber.App,
	health *service.HealthService,
	auth *service.AuthService,
	event *service.EventService,
	booking *service.BookingService,
) {
	app.Get("/health/live", health.Live)
	app.Get("/health/ready", health.Ready)

	api := app.Group("/api/v1")
	api.Get("/health/live", health.Live)
	api.Get("/health/ready", health.Ready)

	auth.Register(api)

	// Setiap route memilih penjaganya sendiri: Require untuk operasi login, Optional hanya untuk katalog publik.
	guards := middleware.NewGuards(auth.VerifyAccess)
	event.Register(api, guards)
	booking.Register(api, guards)
}
