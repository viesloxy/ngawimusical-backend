package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/viesloxy/ngawimusical-backend/app/usecase"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/recover"
	"go.mongodb.org/mongo-driver/mongo/readpref"

	"github.com/viesloxy/ngawimusical-backend/app/model"
	"github.com/viesloxy/ngawimusical-backend/app/repository"
	"github.com/viesloxy/ngawimusical-backend/app/service"
	"github.com/viesloxy/ngawimusical-backend/config"
	"github.com/viesloxy/ngawimusical-backend/database"
	_ "github.com/viesloxy/ngawimusical-backend/docs" // hasil go tool swag init
	"github.com/viesloxy/ngawimusical-backend/helper"
	"github.com/viesloxy/ngawimusical-backend/middleware"
	"github.com/viesloxy/ngawimusical-backend/route"
	"github.com/viesloxy/ngawimusical-backend/worker"
)

// Informasi umum dokumentasi OpenAPI. swag membacanya dari file ini.
//
// @title                      NgawiMusical Backend API
// @version                    1.0
// @description                REST API penjualan tiket konser NgawiMusical.
// @description                Fokus sistem: stok tidak negatif, batas tiket per akun, dan retry yang aman lewat idempotency.
// @description                Register tidak mengembalikan token. Login adalah langkah terpisah.
// @description                Sebagian besar endpoint memerlukan access token. Isi tombol Authorize dengan: Bearer <access_token>.
// @BasePath                   /api/v1
// @securityDefinitions.apikey BearerAuth
// @in                         header
// @name                       Authorization
// @description                Isi dengan: Bearer <access_token>
func main() {
	if err := run(); err != nil {
		slog.Error("aplikasi berhenti", "error", err)
		os.Exit(1)
	}
}

func run() error {
	roleFlag := flag.String("role", "all", "proses yang dijalankan: api, worker, scheduler, all")
	versionFlag := flag.String("version", "dev", "versi aplikasi")
	flag.Parse()

	role := strings.ToLower(strings.TrimSpace(*roleFlag))
	if !validRole(role) {
		return fmt.Errorf("role %q tidak dikenal, pilih api, worker, scheduler, atau all", role)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	logger := newLogger(cfg.App.LogLevel)
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.NewPostgres(ctx, cfg.DB)
	if err != nil {
		return fmt.Errorf("siapkan postgres: %w", err)
	}
	defer pool.Close()

	if err := database.Migrate(ctx, pool); err != nil {
		return fmt.Errorf("jalankan migrasi: %w", err)
	}

	admissionRedis, err := database.NewAdmissionRedis(ctx, cfg.Redis)
	if err != nil {
		return fmt.Errorf("siapkan redis admission: %w", err)
	}
	defer func() {
		_ = admissionRedis.Close()
	}()

	queueRedis, err := database.NewQueueRedis(ctx, cfg.Redis)
	if err != nil {
		return fmt.Errorf("siapkan redis queue: %w", err)
	}
	defer func() {
		_ = queueRedis.Close()
	}()

	mongoClient, err := database.NewMongo(ctx, cfg.Mongo)
	if err != nil {
		return fmt.Errorf("siapkan mongodb: %w", err)
	}
	defer func() {
		_ = mongoClient.Disconnect(context.Background())
	}()

	if err := database.EnsureReviewIndexes(ctx, mongoClient.Database(cfg.Mongo.Database)); err != nil {
		return fmt.Errorf("siapkan index ulasan: %w", err)
	}

	health := service.NewHealthService(
		*versionFlag,
		service.DependencyCheck{Name: "postgres", Check: pool.Ping},
		service.DependencyCheck{Name: "redis_admission", Check: func(ctx context.Context) error {
			return admissionRedis.Ping(ctx).Err()
		}},
		service.DependencyCheck{Name: "redis_queue", Check: func(ctx context.Context) error {
			return queueRedis.Ping(ctx).Err()
		}},
		service.DependencyCheck{Name: "mongodb", Check: func(ctx context.Context) error {
			return mongoClient.Ping(ctx, readpref.Primary())
		}},
	)

	txManager := database.NewTxManager(pool, cfg.DB.RetryMax).WithDeadline(cfg.DB.TxDeadline)

	userRepo := repository.NewUserRepository()
	tokens := helper.NewTokenIssuer(cfg.Auth.AccessSecret, cfg.Auth.Issuer, cfg.Auth.Audience, cfg.Auth.AccessTTL)
	limiter := middleware.NewRedisLimiter(admissionRedis, cfg.Auth.LoginRateLimitPerMin, time.Minute)
	registerLimiter := middleware.NewRedisLimiter(admissionRedis, cfg.Auth.RegisterRateLimitPerMin, time.Minute)

	authUsecase, err := usecase.NewAuthUsecase(userRepo, txManager, tokens, usecase.AuthUsecaseConfig{
		AccessTTL:  cfg.Auth.AccessTTL,
		RefreshTTL: cfg.Auth.RefreshTTL,
		BcryptCost: cfg.Auth.BcryptCost,
	})
	if err != nil {
		return fmt.Errorf("siapkan usecase auth: %w", err)
	}
	// Token email dienkripsi dengan key yang sama dengan token tiket, dibedakan lewat kid.
	mailKey, err := cfg.Auth.TicketKey()
	if err != nil {
		return err
	}
	authUsecase.WithMailOutbox(repository.NewPostgresOutboxRepository(pool), mailKeyID, mailKey)
	authMail := usecase.NewAuthMailUsecase(txManager, repository.NewNotificationRepository(),
		worker.NewSMTPMailer(cfg.Worker.SMTPAddr, cfg.Worker.SMTPFrom, cfg.Worker.SMTPUsername, cfg.Worker.SMTPPassword,
			cfg.App.Env == "production"),
		map[string][]byte{mailKeyID: mailKey}, cfg.Worker.OutboxLease)
	authService := service.NewAuthService(authUsecase, limiter, registerLimiter)

	eventRepo := repository.NewPostgresEventRepository(pool)
	tierRepo := repository.NewPostgresTicketTierRepository(pool)
	staffRepo := repository.NewPostgresEventStaffRepository(pool)
	auditRepo := repository.NewPostgresAuditLogRepository(pool)
	outboxRepo := repository.NewPostgresOutboxRepository(pool)
	inventoryRepo := repository.NewPostgresInventoryMovementRepository(pool)

	eventUsecase := usecase.NewEventUsecase(txManager, eventRepo, tierRepo, staffRepo, auditRepo, outboxRepo).WithCheckoutWindow(cfg.Business.HoldTTL + cfg.Business.ReleaseGrace)
	eventService := service.NewEventService(eventUsecase, []byte(cfg.Auth.CursorSecret))

	bookingRepo := repository.NewPostgresBookingRepository(pool)
	userLimitRepo := repository.NewPostgresUserEventLimitRepository(pool)
	idempotencyRepo := repository.NewPostgresIdempotencyRepository(pool)

	bookingUsecase := usecase.NewBookingUsecase(
		txManager,
		eventRepo,
		tierRepo,
		bookingRepo,
		userLimitRepo,
		idempotencyRepo,
		inventoryRepo,
		outboxRepo,
		auditRepo,
		cfg.Business.HoldTTL,
		cfg.Business.ReleaseGrace,
	)
	hostname, _ := os.Hostname()
	outboxRelay := usecase.NewOutboxRelay(txManager, outboxRepo, worker.NewAsynqPublisher(queueRedis, "default", map[string]string{
		model.OutboxEventEmailVerificationRequested: notificationQueue,
		model.OutboxEventPasswordResetRequested:     notificationQueue,
	}),
		fmt.Sprintf("%s-%d", hostname, os.Getpid()), cfg.Worker.OutboxLease, 100)
	maintenanceUsecase := usecase.NewMaintenanceUsecase(txManager, repository.NewMaintenanceRepository())
	bookingService := service.NewBookingService(bookingUsecase, []byte(cfg.Auth.CursorSecret))

	app := fiber.New(fiber.Config{
		AppName:               cfg.App.Name,
		BodyLimit:             1 << 20,
		ReadTimeout:           5 * time.Second,
		WriteTimeout:          15 * time.Second,
		IdleTimeout:           60 * time.Second,
		ErrorHandler:          helper.ErrorHandler,
		DisableStartupMessage: cfg.App.Env == "production",
	})
	app.Use(recover.New())
	app.Use(middleware.RequestID())
	route.Register(app, health, authService, eventService, bookingService, cfg.App.SwaggerEnabled)

	errCh := make(chan error, 3)

	// Defer di atas menutup PostgreSQL dan Redis, jadi worker dan scheduler harus selesai lebih dulu.
	// Tanpa menunggu, consumer Asynq panic karena Redis tertutup di tengah shutdown-nya.
	var background sync.WaitGroup
	defer func() {
		stop()
		background.Wait()
	}()

	if role == "api" || role == "all" {
		go func() {
			address := fmt.Sprintf(":%d", cfg.App.Port)
			logger.Info("api mendengarkan", "address", address, "env", cfg.App.Env)
			if err := app.Listen(address); err != nil {
				errCh <- fmt.Errorf("http server: %w", err)
			}
		}()
	}

	if role == "worker" || role == "all" {
		background.Go(func() {
			if err := worker.Run(ctx, logger, cfg.Worker, func(ctx context.Context) (string, error) {
				res, err := outboxRelay.RunOnce(ctx)
				if res == (usecase.RelayResult{}) {
					return "", err // putaran kosong tidak perlu dicatat
				}
				return fmt.Sprintf("%+v", res), err
			}); err != nil {
				errCh <- fmt.Errorf("worker: %w", err)
			}
		})
		background.Go(func() {
			deliver := worker.DeliverFunc(authMail.Deliver)
			if err := worker.RunConsumer(ctx, logger, queueRedis, notificationQueue, cfg.Redis.AsynqConcurrency,
				map[string]worker.DeliverFunc{
					model.OutboxEventEmailVerificationRequested: deliver,
					model.OutboxEventPasswordResetRequested:     deliver,
				}, func(err error) bool { return errors.Is(err, usecase.ErrDeliveryPermanent) }); err != nil {
				errCh <- fmt.Errorf("consumer email: %w", err)
			}
		})
	}

	if role == "scheduler" || role == "all" {
		background.Go(func() {
			if err := worker.RunScheduler(ctx, logger, cfg.Worker, func(ctx context.Context, limit int) (int, error) {
				expired, err1 := bookingUsecase.ExpireDue(ctx, limit)
				released, err2 := bookingUsecase.ReleaseHoldsOfCancelledEvents(ctx, limit)
				return expired + released, errors.Join(err1, err2)
			}, func(ctx context.Context) (string, error) {
				res, err := maintenanceUsecase.Purge(ctx)
				return fmt.Sprintf("%+v", res), err
			}); err != nil {
				errCh <- fmt.Errorf("scheduler: %w", err)
			}
		})
	}

	select {
	case <-ctx.Done():
		logger.Info("sinyal berhenti diterima")
	case err := <-errCh:
		stop()
		if err != nil {
			return err
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if role == "api" || role == "all" {
		if err := app.ShutdownWithContext(shutdownCtx); err != nil {
			return fmt.Errorf("hentikan http server: %w", err)
		}
	}

	logger.Info("aplikasi berhenti")
	return nil
}

const (
	// notificationQueue adalah queue Asynq untuk email. Event lain tetap di queue "default".
	notificationQueue = "notification"
	// mailKeyID adalah kid untuk token email terenkripsi di outbox.
	mailKeyID = "mail1"
)

func validRole(role string) bool {
	switch role {
	case "api", "worker", "scheduler", "all":
		return true
	default:
		return false
	}
}

func newLogger(levelName string) *slog.Logger {
	var level slog.Level

	switch strings.ToLower(levelName) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}

	return slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
}
