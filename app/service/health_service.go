package service

import (
	"context"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/helper"
)

// DependencyCheck adalah pemeriksaan satu dependency pada readiness probe.
type DependencyCheck struct {
	Name  string
	Check func(ctx context.Context) error
}

// HealthService menangani liveness dan readiness API.
type HealthService struct {
	version   string
	startedAt time.Time
	checks    []DependencyCheck
}

func NewHealthService(version string, checks ...DependencyCheck) *HealthService {
	return &HealthService{
		version:   version,
		startedAt: time.Now().UTC(),
		checks:    checks,
	}
}

// Live godoc
//
// @Summary      Liveness probe
// @Description  Hanya memeriksa proses API hidup.
// @Tags         health
// @Produce      json
// @Success      200  {object}  helper.SuccessResponse{data=model.HealthLive}
// @Router       /health/live [get]
func (h *HealthService) Live(c *fiber.Ctx) error {
	return helper.OK(c, model.HealthLive{
		Status:  "ok",
		Version: h.version,
		Time:    time.Now().UTC(),
	})
}

// Ready godoc
//
// @Summary      Readiness probe
// @Description  Memeriksa PostgreSQL, Redis admission, Redis queue, dan MongoDB.
// @Tags         health
// @Produce      json
// @Success      200  {object}  helper.SuccessResponse{data=model.HealthReady}
// @Failure      503  {object}  helper.ErrorResponse  "DEPENDENCY_UNAVAILABLE"
// @Router       /health/ready [get]
func (h *HealthService) Ready(c *fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(c.UserContext(), 2*time.Second)
	defer cancel()

	results := make(map[string]string, len(h.checks))
	ready := true

	for _, check := range h.checks {
		if err := check.Check(ctx); err != nil {
			results[check.Name] = "down"
			ready = false
			continue
		}
		results[check.Name] = "up"
	}

	payload := model.HealthReady{
		Status:        "ok",
		Version:       h.version,
		Checks:        results,
		UptimeSeconds: int64(time.Since(h.startedAt).Seconds()),
	}

	if !ready {
		// Envelope error agar client cukup bercabang pada status HTTP dan error.code.
		// error.fields memuat status tiap dependency, contoh {"mongodb": "down"}.
		return helper.Unavailable("DEPENDENCY_UNAVAILABLE", "Sebagian dependency tidak tersedia.").WithFields(results)
	}

	return helper.OK(c, payload)
}
