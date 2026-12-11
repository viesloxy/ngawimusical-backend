package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/helper"
)

// AuthUsecaseConfig berisi parameter yang diberikan pemanggil; usecase tidak membaca environment.
type AuthUsecaseConfig struct {
	AccessTTL  time.Duration
	RefreshTTL time.Duration
	BcryptCost int
}

// AuthUsecase berisi aturan register, login, rotasi refresh token, dan logout.
// Usecase tidak menerima *fiber.Ctx dan tidak menulis SQL.
type AuthUsecase struct {
	users     repository.UserRepository
	tx        repository.TxManager
	tokens    *helper.TokenIssuer
	cfg       AuthUsecaseConfig
	dummyHash string

	// Pengiriman email lewat outbox. Nil berarti token aksi hanya dibuat (dipakai tes lama).
	outbox  repository.OutboxRepository
	mailKID string
	mailKey []byte
}

// WithMailOutbox membuat setiap token verifikasi email dan reset password ikut menulis event outbox
// dalam transaksi yang sama. Token dienkripsi dengan key (32 byte) agar tidak tersimpan mentah.
func (a *AuthUsecase) WithMailOutbox(outbox repository.OutboxRepository, keyID string, key []byte) *AuthUsecase {
	a.outbox, a.mailKID, a.mailKey = outbox, keyID, key
	return a
}

// NewAuthUsecase menyiapkan usecase. Dummy hash dibuat sekali agar login ke akun
// yang tidak ada tetap memakan waktu bcrypt yang sama.
func NewAuthUsecase(users repository.UserRepository, tx repository.TxManager, tokens *helper.TokenIssuer, cfg AuthUsecaseConfig) (*AuthUsecase, error) {
	dummy, err := helper.HashPassword(uuid.NewString(), cfg.BcryptCost)
	if err != nil {
		return nil, err
	}
	return &AuthUsecase{users: users, tx: tx, tokens: tokens, cfg: cfg, dummyHash: dummy}, nil
}

// errInvalidCredentials dipakai untuk semua kegagalan login agar tidak membocorkan keberadaan akun.
var errInvalidCredentials = helper.NewAppError(http.StatusUnauthorized, "UNAUTHENTICATED", "Email atau password salah.")

// ErrSessionInvalid dikembalikan untuk refresh token yang tidak bisa dipakai.
var ErrSessionInvalid = helper.NewAppError(http.StatusUnauthorized, "UNAUTHENTICATED", "Sesi tidak valid, silakan login ulang.")

// Register membuat akun attendee baru. Tidak membuka sesi: login tetap lewat Login.
func (a *AuthUsecase) Register(ctx context.Context, req model.RegisterRequest) error {
	hash, err := helper.HashPassword(req.Password, a.cfg.BcryptCost)
	if err != nil {
		return helper.NewValidationError(map[string]string{"password": "Maksimal 72 byte."})
	}

	return a.tx.WithTx(ctx, func(ctx context.Context, db repository.DBTX) error {
		_, err := a.users.CreateUser(ctx, db, model.User{
			Username:     strings.TrimSpace(req.Username),
			Email:        strings.ToLower(strings.TrimSpace(req.Email)),
			PasswordHash: hash,
			RoleName:     model.RoleAttendee,
			Status:       model.AccountActive,
		})
		switch {
		case errors.Is(err, repository.ErrEmailTaken):
			return helper.Conflict("EMAIL_ALREADY_REGISTERED", "Email sudah terdaftar.").
				WithFields(map[string]string{"email": "Email sudah terdaftar."})
		case errors.Is(err, repository.ErrUsernameTaken):
			return helper.Conflict("USERNAME_TAKEN", "Username sudah digunakan.").
				WithFields(map[string]string{"username": "Username sudah digunakan."})
		}
		return err
	})
}

// Login memeriksa kredensial dan status akun, lalu membuka sesi baru.
// bcrypt (ratusan ms) berjalan di luar transaksi agar koneksi pool tidak tertahan saat lonjakan login.
func (a *AuthUsecase) Login(ctx context.Context, req model.LoginRequest) (model.TokenResponse, error) {
	var user model.User
	err := a.tx.WithTxOnce(ctx, func(ctx context.Context, db repository.DBTX) error {
		var err error
		user, err = a.users.FindByEmail(ctx, db, req.Email)
		return err
	})
	if errors.Is(err, repository.ErrNotFound) {
		// Samakan waktu dengan jalur akun ada.
		helper.ComparePassword(a.dummyHash, req.Password)
		return model.TokenResponse{}, errInvalidCredentials
	}
	if err != nil {
		return model.TokenResponse{}, err
	}

	if !helper.ComparePassword(user.PasswordHash, req.Password) || model.LoginBlockReason(user.Status) != nil {
		return model.TokenResponse{}, errInvalidCredentials
	}

	var session model.TokenResponse
	err = a.tx.WithTx(ctx, func(ctx context.Context, db repository.DBTX) error {
		var err error
		session, err = a.issueSession(ctx, db, user, uuid.NewString(), nil)
		return err
	})
	return session, err
}

// issueSession membuat sesi baru dan menyimpan refresh token-nya.
func (a *AuthUsecase) issueSession(ctx context.Context, db repository.DBTX, user model.User, family string, parentID *int64) (model.TokenResponse, error) {
	session, next, err := a.newSession(user, family, parentID)
	if err != nil {
		return model.TokenResponse{}, err
	}
	if _, err := a.users.CreateRefreshToken(ctx, db, next); err != nil {
		return model.TokenResponse{}, err
	}
	return session, nil
}

// newSession membuat access token JWT dan refresh token baru. Refresh token belum disimpan.
func (a *AuthUsecase) newSession(user model.User, family string, parentID *int64) (model.TokenResponse, model.RefreshToken, error) {
	now := time.Now().UTC()

	access, err := a.tokens.SignAccess(user.ID, user.RoleName, user.AuthVersion, now)
	if err != nil {
		return model.TokenResponse{}, model.RefreshToken{}, err
	}
	raw, err := helper.NewRefreshToken()
	if err != nil {
		return model.TokenResponse{}, model.RefreshToken{}, err
	}

	session := model.TokenResponse{
		AccessToken:  access,
		RefreshToken: raw,
		ExpiresIn:    int64(a.cfg.AccessTTL.Seconds()),
		ExpiresAt:    time.Now().Add(a.cfg.AccessTTL).UTC().Format(time.RFC3339),
	}
	next := model.RefreshToken{
		UserID:    user.ID,
		TokenHash: helper.HashRefreshToken(raw),
		FamilyID:  family,
		ParentID:  parentID,
		ExpiresAt: now.Add(a.cfg.RefreshTTL),
	}
	return session, next, nil
}

// Refresh menukar refresh token lama dengan sesi baru dalam satu transaksi.
// Jika token yang sudah terpakai dikirim lagi, seluruh family dicabut.
func (a *AuthUsecase) Refresh(ctx context.Context, raw string) (model.TokenResponse, error) {
	var session model.TokenResponse
	var family string
	reused := false

	err := a.tx.WithTx(ctx, func(ctx context.Context, db repository.DBTX) error {
		current, err := a.users.FindRefreshTokenByHash(ctx, db, helper.HashRefreshToken(raw))
		if errors.Is(err, repository.ErrNotFound) {
			return ErrSessionInvalid
		}
		if err != nil {
			return err
		}
		family = current.FamilyID

		if current.UsedAt != nil {
			reused = true
			return ErrSessionInvalid
		}
		if !current.IsUsable(time.Now().UTC()) {
			return ErrSessionInvalid
		}

		user, err := a.users.FindByID(ctx, db, current.UserID)
		if errors.Is(err, repository.ErrNotFound) {
			return ErrSessionInvalid
		}
		if err != nil {
			return err
		}
		if model.LoginBlockReason(user.Status) != nil {
			return ErrSessionInvalid
		}

		pair, next, err := a.newSession(user, current.FamilyID, &current.ID)
		if err != nil {
			return err
		}
		if _, err := a.users.RotateRefreshToken(ctx, db, current.ID, next); err != nil {
			if errors.Is(err, repository.ErrConflict) {
				// Dua permintaan paralel memakai token yang sama: yang kalah dianggap pencurian.
				reused = true
				return ErrSessionInvalid
			}
			return err
		}
		session = pair
		return nil
	})

	if reused {
		// Transaksi di atas sudah di-rollback, jadi pencabutan dilakukan terpisah.
		// Context dilepas dari pembatalan request agar klien yang menutup koneksi tidak
		// membatalkan pencabutan, tetapi tetap dibatasi waktu.
		revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if revokeErr := a.tx.WithTx(revokeCtx, func(ctx context.Context, db repository.DBTX) error {
			return a.users.RevokeRefreshFamily(ctx, db, family)
		}); revokeErr != nil {
			return model.TokenResponse{}, revokeErr
		}
		return model.TokenResponse{}, ErrSessionInvalid
	}
	return session, err
}

// Masa berlaku token aksi. Tetap di kode agar konfigurasi wiring tidak perlu berubah.
const (
	verifyEmailTTL   = 24 * time.Hour
	resetPasswordTTL = 30 * time.Minute
)

// errTokenInvalid dikembalikan untuk token aksi yang tidak ada, sudah dipakai, atau kedaluwarsa.
var errTokenInvalid = helper.NewAppError(http.StatusBadRequest, "TOKEN_INVALID", "Token tidak valid atau sudah kedaluwarsa.")

// RequestEmailVerification membuat token verifikasi email untuk user yang sedang login.
// Mengembalikan string kosong bila email sudah terverifikasi. Email dikirim worker lewat outbox.
func (a *AuthUsecase) RequestEmailVerification(ctx context.Context, userID int64) (string, error) {
	var raw string
	err := a.tx.WithTx(ctx, func(ctx context.Context, db repository.DBTX) error {
		user, err := a.users.FindByID(ctx, db, userID)
		if errors.Is(err, repository.ErrNotFound) {
			return ErrSessionInvalid
		}
		if err != nil {
			return err
		}
		if user.EmailVerifiedAt != nil {
			return nil
		}
		raw, err = a.issueActionToken(ctx, db, user, model.PurposeVerifyEmail, verifyEmailTTL)
		return err
	})
	return raw, err
}

// ConfirmEmail menandai email terverifikasi bila token valid, lalu menandai token itu terpakai.
func (a *AuthUsecase) ConfirmEmail(ctx context.Context, raw string) error {
	return a.tx.WithTx(ctx, func(ctx context.Context, db repository.DBTX) error {
		token, err := a.consumeActionToken(ctx, db, raw, model.PurposeVerifyEmail)
		if err != nil {
			return err
		}
		return a.users.MarkEmailVerified(ctx, db, token.UserID)
	})
}

// RequestPasswordReset membuat token reset password bila email terdaftar dan akun aktif.
// Untuk email yang tidak ada atau akun yang diblokir, tidak ada token dan tidak ada error,
// sehingga respons tidak membocorkan keberadaan akun.
func (a *AuthUsecase) RequestPasswordReset(ctx context.Context, email string) (string, error) {
	var raw string
	err := a.tx.WithTx(ctx, func(ctx context.Context, db repository.DBTX) error {
		user, err := a.users.FindByEmail(ctx, db, email)
		if errors.Is(err, repository.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if model.LoginBlockReason(user.Status) != nil {
			return nil
		}
		raw, err = a.issueActionToken(ctx, db, user, model.PurposeResetPassword, resetPasswordTTL)
		return err
	})
	return raw, err
}

// ResetPassword memakai token reset untuk mengganti password. Seluruh sesi user ikut dicabut.
func (a *AuthUsecase) ResetPassword(ctx context.Context, raw, newPassword string) error {
	hash, err := helper.HashPassword(newPassword, a.cfg.BcryptCost)
	if err != nil {
		return helper.NewValidationError(map[string]string{"new_password": "Maksimal 72 byte."})
	}

	return a.tx.WithTx(ctx, func(ctx context.Context, db repository.DBTX) error {
		token, err := a.consumeActionToken(ctx, db, raw, model.PurposeResetPassword)
		if err != nil {
			return err
		}
		user, err := a.users.FindByID(ctx, db, token.UserID)
		if errors.Is(err, repository.ErrNotFound) {
			return errTokenInvalid
		}
		if err != nil {
			return err
		}
		if model.LoginBlockReason(user.Status) != nil {
			return errTokenInvalid
		}
		return a.users.UpdatePassword(ctx, db, user.ID, hash)
	})
}

// issueActionToken menyimpan hash token aksi, menjadwalkan emailnya lewat outbox,
// dan mengembalikan token mentahnya sekali saja.
func (a *AuthUsecase) issueActionToken(ctx context.Context, db repository.DBTX, user model.User, purpose string, ttl time.Duration) (string, error) {
	raw, err := helper.NewRefreshToken()
	if err != nil {
		return "", err
	}
	expiresAt := time.Now().UTC().Add(ttl)
	if err := a.users.CreateIdentityActionToken(ctx, db, model.IdentityActionToken{
		UserID:    user.ID,
		TokenHash: helper.HashRefreshToken(raw),
		Purpose:   purpose,
		ExpiresAt: expiresAt,
	}); err != nil {
		return "", err
	}
	if a.outbox == nil {
		return raw, nil
	}

	sealed, err := helper.SealTicketToken(a.mailKID, a.mailKey, raw)
	if err != nil {
		return "", fmt.Errorf("enkripsi token email: %w", err)
	}
	payload, err := json.Marshal(model.AuthEmailPayload{UserID: user.ID, Email: user.Email, SealedToken: sealed, ExpiresAt: expiresAt})
	if err != nil {
		return "", err
	}
	eventType := model.OutboxEventEmailVerificationRequested
	if purpose == model.PurposeResetPassword {
		eventType = model.OutboxEventPasswordResetRequested
	}
	if err := a.outbox.Create(ctx, db, &model.Outbox{
		ID:               uuid.NewString(),
		AggregateID:      fmt.Sprintf("user:%d", user.ID),
		AggregateVersion: 1, // email bukan perubahan state user; urutan antar-event tidak dipakai
		EventType:        eventType,
		SchemaVersion:    1,
		Payload:          payload,
	}); err != nil {
		return "", fmt.Errorf("tulis outbox email: %w", err)
	}
	return raw, nil
}

// consumeActionToken menandai token terpakai secara atomik. Token yang tidak cocok ditolak generik.
func (a *AuthUsecase) consumeActionToken(ctx context.Context, db repository.DBTX, raw, purpose string) (model.IdentityActionToken, error) {
	token, err := a.users.ConsumeIdentityActionToken(ctx, db, helper.HashRefreshToken(raw), purpose, time.Now().UTC())
	if errors.Is(err, repository.ErrConflict) || errors.Is(err, repository.ErrNotFound) {
		return model.IdentityActionToken{}, errTokenInvalid
	}
	return token, err
}

// Logout mencabut seluruh family dari refresh token yang diberikan.
// Token yang tidak dikenal tetap dianggap berhasil agar tidak membocorkan informasi.
func (a *AuthUsecase) Logout(ctx context.Context, raw string) error {
	return a.tx.WithTx(ctx, func(ctx context.Context, db repository.DBTX) error {
		current, err := a.users.FindRefreshTokenByHash(ctx, db, helper.HashRefreshToken(raw))
		if errors.Is(err, repository.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return a.users.RevokeRefreshFamily(ctx, db, current.FamilyID)
	})
}

// ErrInvalidAccessToken menandakan access token tidak sah: tanda tangan salah, akun tidak aktif,
// atau auth_version sudah berubah. Service memetakannya ke 401.
var ErrInvalidAccessToken = errors.New("access token tidak valid")

// AccessIdentity adalah identitas aktor hasil verifikasi access token.
type AccessIdentity struct {
	UserID int64
	Role   string
}

// VerifyAccess memeriksa JWT lalu memastikan akun masih aktif dan auth_version belum berubah.
// Satu query baca tanpa transaksi. Permission tidak dimuat: otorisasi memakai role dan ownership (ADR-08).
// Gangguan database dikembalikan apa adanya agar tidak tersamar sebagai 401.
func (a *AuthUsecase) VerifyAccess(ctx context.Context, raw string) (AccessIdentity, error) {
	claims, err := a.tokens.ParseAccess(raw)
	if err != nil {
		return AccessIdentity{}, ErrInvalidAccessToken
	}

	var identity AccessIdentity
	err = a.tx.WithRead(ctx, func(ctx context.Context, db repository.DBTX) error {
		user, err := a.users.FindByID(ctx, db, claims.UserID)
		if errors.Is(err, repository.ErrNotFound) {
			return ErrInvalidAccessToken
		}
		if err != nil {
			return err
		}
		if model.LoginBlockReason(user.Status) != nil || user.AuthVersion != claims.AuthVersion {
			return ErrInvalidAccessToken
		}
		identity = AccessIdentity{UserID: user.ID, Role: user.RoleName}
		return nil
	})
	return identity, err
}

// Profile mengembalikan profil milik user yang sedang login.
func (a *AuthUsecase) Profile(ctx context.Context, userID int64) (model.ProfileResponse, error) {
	var user model.User
	err := a.tx.WithTxOnce(ctx, func(ctx context.Context, db repository.DBTX) error {
		var err error
		user, err = a.users.FindByID(ctx, db, userID)
		return err
	})
	if err != nil {
		return model.ProfileResponse{}, err
	}
	return model.ProfileResponse{
		ID:       user.ID,
		Username: user.Username,
		Email:    user.Email,
		Role:     user.RoleName,
	}, nil
}
