package service

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v2"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
	"github.com/viesloxy/ngawimusical-backend/helper"
	"github.com/viesloxy/ngawimusical-backend/middleware"
)

// AuthService adalah lapisan HTTP untuk endpoint auth. Logika dan akses data berada di usecase.AuthUsecase.
type AuthService struct {
	usecase         *usecase.AuthUsecase
	limiter         middleware.Limiter
	registerLimiter middleware.Limiter
}

func NewAuthService(uc *usecase.AuthUsecase, limiter, registerLimiter middleware.Limiter) *AuthService {
	return &AuthService{usecase: uc, limiter: limiter, registerLimiter: registerLimiter}
}

// registeredPath adalah halaman status setelah register sukses (header Location).
const registeredPath = "/api/v1/auth/register/created"

// Register memasang seluruh route auth di bawah router. Dipanggil sekali dari wiring utama.
func (s *AuthService) Register(router fiber.Router) {
	auth := router.Group("/auth")
	auth.Post("/register", s.limitRegister, s.RegisterUser)
	auth.Get("/register/created", s.RegisteredStatus)
	auth.Post("/login", s.limitLogin, s.Login)
	auth.Post("/refresh", s.Refresh)
	auth.Post("/logout", s.Logout)
	auth.Get("/me", middleware.RequireAuth(s.VerifyAccess), s.Profile)
	auth.Post("/verify-email/request", middleware.RequireAuth(s.VerifyAccess), s.RequestEmailVerification)
	auth.Post("/verify-email", s.limitByIP("verify"), s.ConfirmEmail)
	auth.Post("/password/forgot", s.limitByIP("forgot"), s.ForgotPassword)
	auth.Post("/password/reset", s.limitByIP("reset"), s.ResetPassword)
}

// RequestEmailVerification menangani POST /api/v1/auth/verify-email/request.
// Respons 204 untuk alur token aksi tidak membocorkan apakah akun atau token ada.
// Token mentah belum dikirim ke user karena layanan email belum ada; usecase hanya mengembalikannya ke pemanggil.
func (s *AuthService) RequestEmailVerification(c *fiber.Ctx) error {
	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}
	if _, err := s.usecase.RequestEmailVerification(c.UserContext(), actor.UserID); err != nil {
		return err
	}
	return helper.NoContent(c)
}

// ConfirmEmail menangani POST /api/v1/auth/verify-email.
func (s *AuthService) ConfirmEmail(c *fiber.Ctx) error {
	var req model.VerifyEmailRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.NewAppError(http.StatusBadRequest, "MALFORMED_JSON", "Format request tidak valid.")
	}
	if err := helper.Validate(req); err != nil {
		return err
	}
	if err := s.usecase.ConfirmEmail(c.UserContext(), req.Token); err != nil {
		return err
	}
	return helper.NoContent(c)
}

// ForgotPassword menangani POST /api/v1/auth/password/forgot.
func (s *AuthService) ForgotPassword(c *fiber.Ctx) error {
	var req model.ForgotPasswordRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.NewAppError(http.StatusBadRequest, "MALFORMED_JSON", "Format request tidak valid.")
	}
	if err := helper.Validate(req); err != nil {
		return err
	}
	normalized := strings.ToLower(strings.TrimSpace(req.Email))
	// Batas ganda: per pasangan email|IP dan per email, agar penyerang dari banyak IP tetap terbatas.
	if err := s.enforceLimit(c, "forgot:pair:"+normalized+"|"+c.IP()); err != nil {
		return err
	}
	// Batas per email tidak menolak request: token baru hanya tidak dibuat, dan respons tetap 204,
	// sehingga pemilik akun tidak terkunci dari pemulihan dan penyerang tidak tahu email terdaftar.
	allowed, _, err := s.limiter.Allow(c.UserContext(), "forgot:email:"+normalized)
	if err != nil || !allowed {
		return helper.NoContent(c)
	}
	if _, err := s.usecase.RequestPasswordReset(c.UserContext(), req.Email); err != nil {
		return err
	}
	return helper.NoContent(c)
}

// ResetPassword menangani POST /api/v1/auth/password/reset.
func (s *AuthService) ResetPassword(c *fiber.Ctx) error {
	var req model.ResetPasswordRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.NewAppError(http.StatusBadRequest, "MALFORMED_JSON", "Format request tidak valid.")
	}
	if err := helper.Validate(req); err != nil {
		return err
	}
	if err := s.usecase.ResetPassword(c.UserContext(), req.Token, req.NewPassword); err != nil {
		return err
	}
	return helper.NoContent(c)
}

// RegisterUser menangani POST /api/v1/auth/register.
func (s *AuthService) RegisterUser(c *fiber.Ctx) error {
	var req model.RegisterRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.NewAppError(http.StatusBadRequest, "MALFORMED_JSON", "Format request tidak valid.")
	}
	if err := helper.Validate(req); err != nil {
		return err
	}

	if err := s.usecase.Register(c.UserContext(), req); err != nil {
		return err
	}
	// Tanpa token: user harus login. Respons hanya menunjuk ke halaman status pendaftaran.
	c.Set(fiber.HeaderLocation, registeredPath)
	return helper.Created(c, fiber.Map{"state": "CREATED"})
}

// RegisteredStatus menangani GET /api/v1/auth/register/created. Hanya berisi status, tanpa token.
func (s *AuthService) RegisteredStatus(c *fiber.Ctx) error {
	return helper.OK(c, fiber.Map{"state": "CREATED"})
}

// Login menangani POST /api/v1/auth/login.
func (s *AuthService) Login(c *fiber.Ctx) error {
	var req model.LoginRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.NewAppError(http.StatusBadRequest, "MALFORMED_JSON", "Format request tidak valid.")
	}
	if err := helper.Validate(req); err != nil {
		return err
	}

	// Batas per pasangan (email, IP) membatasi tebakan dari satu sumber terhadap satu akun.
	// Kunci tidak dibagi dengan pengguna lain, sehingga tebakan orang luar tidak bisa
	// mengunci login pemilik akun dari IP-nya sendiri.
	// ponytail: botnet dengan banyak IP masih bisa menebak lebih cepat; tambahkan backoff atau CAPTCHA bila perlu.
	if err := s.enforceLimit(c, "login:pair:"+strings.ToLower(strings.TrimSpace(req.Email))+"|"+c.IP()); err != nil {
		return err
	}

	session, err := s.usecase.Login(c.UserContext(), req)
	if err != nil {
		return err
	}
	return helper.OK(c, session)
}

// Refresh menangani POST /api/v1/auth/refresh.
func (s *AuthService) Refresh(c *fiber.Ctx) error {
	var req model.RefreshRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.NewAppError(http.StatusBadRequest, "MALFORMED_JSON", "Format request tidak valid.")
	}
	if err := helper.Validate(req); err != nil {
		return err
	}

	session, err := s.usecase.Refresh(c.UserContext(), req.RefreshToken)
	if err != nil {
		return err
	}
	return helper.OK(c, session)
}

// Logout menangani POST /api/v1/auth/logout.
func (s *AuthService) Logout(c *fiber.Ctx) error {
	var req model.LogoutRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.NewAppError(http.StatusBadRequest, "MALFORMED_JSON", "Format request tidak valid.")
	}
	if err := helper.Validate(req); err != nil {
		return err
	}

	if err := s.usecase.Logout(c.UserContext(), req.RefreshToken); err != nil {
		return err
	}
	return helper.NoContent(c)
}

// Profile menangani GET /api/v1/auth/me.
func (s *AuthService) Profile(c *fiber.Ctx) error {
	actor, ok := middleware.GetActor(c)
	if !ok {
		return helper.Unauthenticated()
	}

	profile, err := s.usecase.Profile(c.UserContext(), actor.UserID)
	if err != nil {
		return helper.Unauthenticated()
	}
	return helper.OK(c, profile)
}

// limitByIP membatasi jumlah request per IP untuk satu jenis aksi auth.
func (s *AuthService) limitByIP(action string) fiber.Handler {
	return func(c *fiber.Ctx) error {
		if err := s.enforceLimit(c, action+":ip:"+c.IP()); err != nil {
			return err
		}
		return c.Next()
	}
}

// limitLogin membatasi percobaan login per IP. IP diambil dari koneksi socket, sehingga
// header X-Forwarded-For hanya dipercaya bila wiring utama mengaktifkan trusted proxy.
func (s *AuthService) limitLogin(c *fiber.Ctx) error {
	if err := s.enforceLimit(c, "login:ip:"+c.IP()); err != nil {
		return err
	}
	return c.Next()
}

// enforceLimit memeriksa satu kunci limiter. Bila Redis tidak tersedia, limiter turun ke
// penghitung per proses (ADR-11), jadi request tetap dibatasi tetapi tidak lintas replica.
func (s *AuthService) enforceLimit(c *fiber.Ctx, key string) error {
	return enforceWith(c, s.limiter, key)
}

// limitRegister membatasi percobaan register per IP dengan limiter sendiri.
func (s *AuthService) limitRegister(c *fiber.Ctx) error {
	if err := enforceWith(c, s.registerLimiter, "register:ip:"+c.IP()); err != nil {
		return err
	}
	return c.Next()
}

func enforceWith(c *fiber.Ctx, limiter middleware.Limiter, key string) error {
	allowed, wait, err := limiter.Allow(c.UserContext(), key)
	if err != nil {
		return helper.Unavailable("SYSTEM_BUSY", "Sistem sedang sibuk, coba lagi.")
	}
	if !allowed {
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		return helper.NewAppError(http.StatusTooManyRequests, "RATE_LIMITED", "Terlalu banyak percobaan, coba lagi nanti.").WithRetryable(true)
	}
	return nil
}

// VerifyAccess adalah verifier access token untuk middleware route. Verifikasi berada di usecase;
// service hanya memetakan hasilnya ke middleware.Actor dan error 401.
func (s *AuthService) VerifyAccess(ctx context.Context, raw string) (middleware.Actor, error) {
	identity, err := s.usecase.VerifyAccess(ctx, raw)
	if errors.Is(err, usecase.ErrInvalidAccessToken) {
		return middleware.Actor{}, middleware.ErrInvalidToken
	}
	if err != nil {
		return middleware.Actor{}, err
	}
	return middleware.Actor{UserID: identity.UserID, Role: identity.Role}, nil
}
