package model

import "time"

// Berkas ini berisi bentuk response yang sebelumnya disusun dengan fiber.Map.
// Tujuannya agar Swagger dapat menjelaskan isi response dengan tipe yang jelas.

// RegisterState adalah data pada respons register dan halaman status pendaftaran.
type RegisterState struct {
	State string `json:"state" example:"CREATED"`
}

// EventPage adalah data pada GET /api/v1/events.
type EventPage struct {
	Items      []EventListResponse `json:"items"`
	NextCursor string              `json:"next_cursor,omitempty"`
}

// BookingPage adalah data pada GET /api/v1/bookings.
type BookingPage struct {
	Items      []BookingResponse `json:"items"`
	NextCursor string            `json:"next_cursor,omitempty"`
}

// HealthLive adalah data pada GET /health/live.
type HealthLive struct {
	Status  string    `json:"status" example:"ok"`
	Version string    `json:"version" example:"dev"`
	Time    time.Time `json:"time"`
}

// HealthReady adalah data pada GET /health/ready saat semua dependency tersedia.
type HealthReady struct {
	Status        string            `json:"status" example:"ok"`
	Version       string            `json:"version" example:"dev"`
	Checks        map[string]string `json:"checks"`
	UptimeSeconds int64             `json:"uptime_seconds" example:"120"`
}

// CancelEventRequest adalah payload pembatalan event.
type CancelEventRequest struct {
	Reason string `json:"reason" validate:"required,min=3,max=500" example:"Cuaca tidak memungkinkan"`
}
