package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/viesloxy/ngawimusical-backend/app/repository/testfake"
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/app/service"
	"github.com/viesloxy/ngawimusical-backend/helper"
	"github.com/viesloxy/ngawimusical-backend/middleware"
)

const testRegisterBody = `{"username":"arsalan","email":"a@example.com","password":"rahasia123"}`

// newAuthApp memasang route auth dengan repository dalam memori dan limiter yang diberikan.
func newAuthApp(t *testing.T, limiter middleware.Limiter) *fiber.App {
	t.Helper()

	repo := testfake.NewUserRepo()
	secret, err := helper.NewRefreshToken()
	if err != nil {
		t.Fatalf("buat secret acak: %v", err)
	}
	tokens := helper.NewTokenIssuer(secret, "ngawimusical", "ngawimusical-api", 15*time.Minute)
	uc, err := usecase.NewAuthUsecase(repo, testfake.Tx{}, tokens, usecase.AuthUsecaseConfig{
		AccessTTL:  15 * time.Minute,
		RefreshTTL: 24 * time.Hour,
		BcryptCost: 4,
	})
	if err != nil {
		t.Fatalf("buat usecase: %v", err)
	}

	app := fiber.New(fiber.Config{ErrorHandler: helper.ErrorHandler})
	service.NewAuthService(uc, limiter, limiter).Register(app.Group("/api/v1"))
	return app
}

func postJSON(t *testing.T, app *fiber.App, path, body string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return doRequest(t, app, req)
}

func doRequest(t *testing.T, app *fiber.App, req *http.Request) (*http.Response, []byte) {
	t.Helper()

	resp, err := app.Test(req, -1)
	if err != nil {
		t.Fatalf("jalankan request: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

func errorCode(t *testing.T, body []byte) string {
	t.Helper()

	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("body bukan error envelope: %s", body)
	}
	return payload.Error.Code
}

func TestRegisterReturns201WithoutTokens(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(5, time.Minute))

	resp, body := postJSON(t, app, "/api/v1/auth/register", testRegisterBody, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register harus 201, dapat %d: %s", resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); loc != "/api/v1/auth/register/created" {
		t.Fatalf("Location = %q, want halaman status register", loc)
	}
	if bytes.Contains(body, []byte(`"access_token"`)) || bytes.Contains(body, []byte(`"refresh_token"`)) {
		t.Fatalf("respons register tidak boleh berisi token: %s", body)
	}
}

func TestRegisteredStatusPageReturns200(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(5, time.Minute))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/register/created", nil)
	resp, body := doRequest(t, app, req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("halaman status harus 200, dapat %d: %s", resp.StatusCode, body)
	}
	if bytes.Contains(body, []byte(`"access_token"`)) {
		t.Fatalf("halaman status tidak boleh berisi token: %s", body)
	}
}

func TestRegisterWithInvalidPayloadReturns422(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(5, time.Minute))

	resp, _ := postJSON(t, app, "/api/v1/auth/register", `{"username":"arsalan","password":"rahasia123"}`, nil)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("email kosong harus 422, dapat %d", resp.StatusCode)
	}
}

func TestMeWithoutTokenReturns401(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(5, time.Minute))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	resp, body := doRequest(t, app, req)
	if resp.StatusCode != http.StatusUnauthorized || errorCode(t, body) != "UNAUTHENTICATED" {
		t.Fatalf("/me tanpa token harus 401 UNAUTHENTICATED, dapat %d: %s", resp.StatusCode, body)
	}
}

func TestMeWithValidTokenReturns200(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(5, time.Minute))

	postJSON(t, app, "/api/v1/auth/register", testRegisterBody, nil)
	_, body := postJSON(t, app, "/api/v1/auth/login", `{"email":"a@example.com","password":"rahasia123"}`, nil)
	var session struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &session); err != nil {
		t.Fatalf("decode register: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+session.Data.AccessToken)
	resp, body := doRequest(t, app, req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/me dengan token valid harus 200, dapat %d: %s", resp.StatusCode, body)
	}
}

func TestLoginWrongPasswordReturns401(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(5, time.Minute))
	postJSON(t, app, "/api/v1/auth/register", testRegisterBody, nil)

	resp, body := postJSON(t, app, "/api/v1/auth/login", `{"email":"a@example.com","password":"salah-sekali"}`, nil)
	if resp.StatusCode != http.StatusUnauthorized || errorCode(t, body) != "UNAUTHENTICATED" {
		t.Fatalf("login salah harus 401, dapat %d: %s", resp.StatusCode, body)
	}
}

func TestLoginOverLimitReturns429WithRetryAfter(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(5, time.Minute))
	headers := map[string]string{"X-Forwarded-For": "203.0.113.7"}
	attempt := `{"email":"a@example.com","password":"salah-sekali"}`

	for i := 0; i < 5; i++ {
		postJSON(t, app, "/api/v1/auth/login", attempt, headers)
	}

	resp, body := postJSON(t, app, "/api/v1/auth/login", attempt, headers)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("percobaan ke-6 harus 429, dapat %d: %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("respons 429 harus menyertakan Retry-After")
	}
}

func TestForgotPasswordReturns204ForUnknownEmail(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(100, time.Minute))

	resp, _ := postJSON(t, app, "/api/v1/auth/password/forgot", `{"email":"tidak@ada.com"}`, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("email tidak terdaftar harus 204, dapat %d", resp.StatusCode)
	}
}

func TestResetPasswordWithUnknownTokenReturns400(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(100, time.Minute))

	resp, body := postJSON(t, app, "/api/v1/auth/password/reset", `{"token":"token-palsu","new_password":"passwordbaru1"}`, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("token tidak valid harus 400, dapat %d", resp.StatusCode)
	}
	if code := errorCode(t, body); code != "TOKEN_INVALID" {
		t.Fatalf("kode harus TOKEN_INVALID, dapat %s", code)
	}
}

func TestVerifyEmailRequestWithoutTokenReturns401(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(100, time.Minute))

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/verify-email/request", nil)
	resp, _ := doRequest(t, app, req)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tanpa token harus 401, dapat %d", resp.StatusCode)
	}
}

func TestVerifyEmailRequestIsLimitedPerUser(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(2, time.Minute))

	postJSON(t, app, "/api/v1/auth/register", testRegisterBody, nil)
	_, body := postJSON(t, app, "/api/v1/auth/login", `{"email":"a@example.com","password":"rahasia123"}`, nil)
	var session struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &session); err != nil {
		t.Fatalf("decode login: %v", err)
	}

	request := func() (*http.Response, []byte) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/verify-email/request", nil)
		req.Header.Set("Authorization", "Bearer "+session.Data.AccessToken)
		return doRequest(t, app, req)
	}
	for i := 0; i < 2; i++ {
		if resp, body := request(); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("permintaan #%d harus 204, dapat %d: %s", i+1, resp.StatusCode, body)
		}
	}
	if resp, body := request(); resp.StatusCode != http.StatusTooManyRequests || errorCode(t, body) != "RATE_LIMITED" {
		t.Fatalf("permintaan ke-3 harus 429 RATE_LIMITED, dapat %d: %s", resp.StatusCode, body)
	}
}

func TestRegisterOverLimitReturns429(t *testing.T) {
	app := newAuthApp(t, middleware.NewMemoryLimiter(5, time.Minute))

	for i := 0; i < 5; i++ {
		body := fmt.Sprintf(`{"username":"bulk%d","email":"bulk%d@example.com","password":"rahasia123"}`, i, i)
		postJSON(t, app, "/api/v1/auth/register", body, nil)
	}
	body := `{"username":"bulk_terakhir","email":"bulk_terakhir@example.com","password":"rahasia123"}`
	resp, respBody := postJSON(t, app, "/api/v1/auth/register", body, nil)
	if resp.StatusCode != http.StatusTooManyRequests || errorCode(t, respBody) != "RATE_LIMITED" {
		t.Fatalf("register ke-6 harus 429 RATE_LIMITED, dapat %d: %s", resp.StatusCode, respBody)
	}
}

// flakyUsers membungkus repo dalam memori: bisa dibuat gagal dan menghitung pembacaan permission.
type flakyUsers struct {
	*testfake.UserRepo
	findErr   error
	permCalls int
}

func (f *flakyUsers) FindByID(ctx context.Context, db repository.DBTX, id int64) (model.User, error) {
	if f.findErr != nil {
		return model.User{}, f.findErr
	}
	return f.UserRepo.FindByID(ctx, db, id)
}

func (f *flakyUsers) ListPermissions(ctx context.Context, db repository.DBTX, id int64) ([]string, error) {
	f.permCalls++
	return f.UserRepo.ListPermissions(ctx, db, id)
}

// loggedInApp mengembalikan app, repo pembungkus, dan access token milik user yang sudah login.
func loggedInApp(t *testing.T) (*fiber.App, *flakyUsers, string) {
	t.Helper()
	repo := &flakyUsers{UserRepo: testfake.NewUserRepo()}
	secret, _ := helper.NewRefreshToken()
	tokens := helper.NewTokenIssuer(secret, "ngawimusical", "ngawimusical-api", 15*time.Minute)
	uc, err := usecase.NewAuthUsecase(repo, testfake.Tx{}, tokens, usecase.AuthUsecaseConfig{
		AccessTTL: 15 * time.Minute, RefreshTTL: 24 * time.Hour, BcryptCost: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	limiter := middleware.NewMemoryLimiter(50, time.Minute)
	app := fiber.New(fiber.Config{ErrorHandler: helper.ErrorHandler})
	service.NewAuthService(uc, limiter, limiter).Register(app.Group("/api/v1"))

	postJSON(t, app, "/api/v1/auth/register", testRegisterBody, nil)
	_, body := postJSON(t, app, "/api/v1/auth/login", `{"email":"a@example.com","password":"rahasia123"}`, nil)
	var session struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &session)
	return app, repo, session.Data.AccessToken
}

func getMe(t *testing.T, app *fiber.App, token string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, _ := doRequest(t, app, req)
	return resp
}

func TestAccessVerificationDoesNotLoadPermissionsOnEveryRequest(t *testing.T) {
	app, repo, token := loggedInApp(t)

	if resp := getMe(t, app, token); resp.StatusCode != http.StatusOK {
		t.Fatalf("/me = %d; want 200", resp.StatusCode)
	}
	if repo.permCalls != 0 {
		t.Errorf("ListPermissions dipanggil %d kali; permission tidak dipakai route mana pun", repo.permCalls)
	}
}

func TestDatabaseOutageDuringTokenCheckIsNot401(t *testing.T) {
	app, repo, token := loggedInApp(t)
	repo.findErr = helper.Unavailable("SYSTEM_BUSY", "sibuk")

	if resp := getMe(t, app, token); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("gangguan DB = %d; want 503 agar klien tidak mengira sesi habis", resp.StatusCode)
	}
}

func TestDeletedUserWithValidTokenIs401(t *testing.T) {
	app, repo, token := loggedInApp(t)
	repo.Users = map[int64]model.User{}

	if resp := getMe(t, app, token); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("user tidak ada = %d; want 401", resp.StatusCode)
	}
}
