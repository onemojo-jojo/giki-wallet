package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/hash-walker/giki-wallet/internal/api"
	"github.com/hash-walker/giki-wallet/internal/audit"
	"github.com/hash-walker/giki-wallet/internal/auth"
	"github.com/hash-walker/giki-wallet/internal/config"
	"github.com/hash-walker/giki-wallet/internal/config_management"
	"github.com/hash-walker/giki-wallet/internal/feedback"
	"github.com/hash-walker/giki-wallet/internal/github"
	"github.com/hash-walker/giki-wallet/internal/logging"
	"github.com/hash-walker/giki-wallet/internal/mailer"
	"github.com/hash-walker/giki-wallet/internal/monitoring"
	"github.com/hash-walker/giki-wallet/internal/payment"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	"github.com/hash-walker/giki-wallet/internal/transport"
	"github.com/hash-walker/giki-wallet/internal/turnstile"
	"github.com/hash-walker/giki-wallet/internal/user"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/go-chi/cors"
	"github.com/joho/godotenv"
)

func main() {
	// ctx ends when Docker stops the container, which also stops all background work.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logging.Setup(os.Stdout)
	_ = godotenv.Load()

	cfg := config.LoadConfig()

	jazzCashClient := gateway.NewJazzCashClient(
		cfg.Jazzcash.MerchantID,
		cfg.Jazzcash.Password,
		cfg.Jazzcash.IntegritySalt,
		cfg.Jazzcash.MerchantMPIN,
		cfg.Jazzcash.CardCallbackURL,
		cfg.Jazzcash.BaseURL,
		cfg.Jazzcash.WalletPaymentURl,
		cfg.Jazzcash.CardPaymentURL,
		cfg.Jazzcash.StatusInquiryURL,
	)

	newMailer := mailer.NewGraphSender(
		cfg.Mailer.ClientID,
		cfg.Mailer.TenantID,
		cfg.Mailer.ClientSecret,
		cfg.Mailer.SenderEmail,
	)

	dbConfig, err := pgxpool.ParseConfig(cfg.Database.DbURL)
	if err != nil {
		log.Fatalf("Unable to parse database connection string: %v", err)
	}

	dbConfig.MaxConns = 60
	dbConfig.MinConns = 10
	dbConfig.MaxConnLifetime = 1 * time.Hour
	dbConfig.MaxConnIdleTime = 30 * time.Minute
	dbConfig.HealthCheckPeriod = 1 * time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, dbConfig)

	if err != nil {
		log.Fatalf("Unable to connect to database: %v", err)
	}

	inquiryRateLimiter := payment.NewRateLimiter(50)

	// Initialize Worker first
	newWorker := worker.NewWorker(pool, newMailer)

	// Initialize Services with dependencies
	auditService := audit.NewService(pool)

	// Config Service (Initialize early for dependencies)
	configService := config_management.NewService(pool)
	if err := configService.Initialize(ctx); err != nil {
		log.Printf("Warning: Failed to initialize system configs: %v", err)
	}
	configHandler := config_management.NewHandler(configService)

	// Load App Timezone
	loc, err := time.LoadLocation(cfg.Server.AppTimezone)
	if err != nil {
		log.Fatalf("Critical: Failed to load application timezone %s: %v", cfg.Server.AppTimezone, err)
	}

	userService := user.NewService(pool, newWorker)
	turnstileHostnames := turnstile.ParseHostnames(cfg.Turnstile.AllowedHostnames)
	turnstileVerifier := turnstile.NewCloudflareVerifier(turnstile.Config{
		Secret:           cfg.Turnstile.Secret,
		AllowedHostnames: turnstileHostnames,
	})
	userHandler := user.NewHandler(userService, auditService, turnstileVerifier)
	authService := auth.NewService(pool, cfg.Secrets.JWTSecret, newWorker)
	authHandler := auth.NewHandler(authService, auditService, cfg.Server.RefreshTokenCookiePath, turnstileVerifier)
	auditHandler := audit.NewHandler(auditService)
	walletService := wallet.NewService(pool, cfg.Secrets.LedgerSecret)
	walletHandler := wallet.NewHandler(walletService)
	paymentService := payment.NewService(pool, jazzCashClient, walletService, inquiryRateLimiter, configService, cfg.Server.AppURL, newWorker)
	paymentHandler := payment.NewHandler(paymentService, walletService)
	transportService := transport.NewService(pool, walletService, newWorker, loc)
	transportHandler := transport.NewHandler(transportService, auditService, turnstileVerifier)

	configHandler.SetAudit(auditService)

	// Wire reconciliation callbacks (after both services are constructed)
	newWorker.SetReconciler(paymentService.ReconcileTransaction)
	newWorker.SetStaleFetcher(paymentService.StalePendingRefNos)
	newWorker.StartJobTicker(ctx, 10)
	newWorker.StartStatusTicker(ctx)

	feedbackService := feedback.NewService(pool)
	feedbackHandler := feedback.NewHandler(feedbackService)

	githubHandler := github.NewHandler(github.NewContributorCache(nil))

	srv := api.NewServer(userHandler, authHandler, paymentHandler, transportHandler, walletHandler, newWorker, auditService, auditHandler, configHandler, feedbackHandler, githubHandler)
	metrics := monitoring.New(pool)
	metrics.Register(gateway.Collectors()...)
	metrics.Register(payment.StateCollectors()...)
	metrics.Register(transport.BookingCollectors()...)
	metrics.Register(worker.QueueCollectors()...)
	metrics.Register(audit.Collectors()...)
	go payment.RunStateMetrics(ctx, cfg.Database.DbURL)
	go transport.RunBookingStateMetrics(ctx, cfg.Database.DbURL)
	go worker.RunQueueMetrics(ctx, cfg.Database.DbURL)
	srv.Router.Use(metrics.Middleware)
	srv.MountRoutes()
	srv.Router.Get("/metrics", metrics.ServeHTTP)
	srv.Router.Get("/ready", monitoring.Readiness(pool))
	srv.Router.Post("/frontend/status", monitoring.FrontendStatus())
	if err := metrics.InitRoutes(srv.Router); err != nil {
		log.Printf("Warning: error counters do not start at zero: %v", err)
	}

	allowedOrigins := []string{strings.TrimRight(cfg.Server.AppURL, "/")}
	if os.Getenv("ENV") != "production" {
		allowedOrigins = append(allowedOrigins, "http://localhost:3000", "http://localhost:5173")
	}

	c := cors.New(cors.Options{
		AllowedOrigins:   allowedOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS", "PATCH"},
		AllowedHeaders:   []string{"Content-Type", "Authorization", "X-Requested-With"},
		AllowCredentials: true,
		Debug:            os.Getenv("ENV") != "production",
	})

	handler := c.Handler(srv.Router)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080" // Default port
	}

	server := &http.Server{
		Addr:    ":" + port,
		Handler: handler,
	}
	// start the worker
	cleanupDone := transport.StartCleanupWorker(ctx, pool, 30*time.Second)

	log.Printf("Server starting on port %s\n", port)
	serverErr := make(chan error, 1)
	go func() { serverErr <- server.ListenAndServe() }()

	failed := false
	select {
	case <-ctx.Done():
		log.Print("Shutting down")
	case err := <-serverErr:
		log.Printf("HTTP server stopped: %v", err)
		failed = true
		stop()
	}

	if err := shutdown(server, newWorker, cleanupDone, shutdownDrainTime); err != nil {
		// Something still uses the pool, and closing it would wait for that.
		log.Printf("Shutdown was not clean: %v", err)
		os.Exit(1)
	}
	pool.Close()
	if failed {
		os.Exit(1)
	}
	log.Print("Shutdown complete")
}
