package middleware

import "github.com/gofiber/fiber/v2"

// Guards adalah pasangan penjaga autentikasi yang dipasang per route oleh tiap service.
// Setiap route wajib memilih salah satu: Require (login wajib, 401 bila tidak sah) atau
// Optional (publik, Actor diisi bila token sah). Route tanpa penjaga tidak boleh ada.
type Guards struct {
	Require  fiber.Handler
	Optional fiber.Handler
}

// NewGuards membuat kedua penjaga dari satu verifier token.
func NewGuards(verify AccessVerifier) Guards {
	return Guards{Require: RequireAuth(verify), Optional: OptionalAuth(verify)}
}
