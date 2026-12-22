// Command fastcatalogd serves the API and, in later phases, the scheduler and
// job workers.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/carloseur24/fastcatalog-api/internal/auth"
	authpostgres "github.com/carloseur24/fastcatalog-api/internal/auth/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/billing"
	billingpostgres "github.com/carloseur24/fastcatalog-api/internal/billing/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/catalog"
	"github.com/carloseur24/fastcatalog-api/internal/config"
	"github.com/carloseur24/fastcatalog-api/internal/db"
	"github.com/carloseur24/fastcatalog-api/internal/httpapi"
	"github.com/carloseur24/fastcatalog-api/internal/jobs"
	"github.com/carloseur24/fastcatalog-api/internal/product"
	productpostgres "github.com/carloseur24/fastcatalog-api/internal/product/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/shortener"
	shortenerpostgres "github.com/carloseur24/fastcatalog-api/internal/shortener/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/source"
	"github.com/carloseur24/fastcatalog-api/internal/stock"
	stockpostgres "github.com/carloseur24/fastcatalog-api/internal/stock/postgres"
	"github.com/carloseur24/fastcatalog-api/internal/workers"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	if err := run(logger); err != nil {
		logger.Error("fastcatalogd stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	database, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer database.Close()

	var tenantID uuid.UUID
	if err := database.Pool.QueryRow(ctx,
		`SELECT id FROM tenants WHERE slug = $1`, cfg.TenantSlug).Scan(&tenantID); err != nil {
		return fmt.Errorf("resolve tenant %q: %w", cfg.TenantSlug, err)
	}

	catalogCache := catalog.NewCache(database.Pool, logger, 60*time.Second)
	go catalogCache.Listen(ctx, cfg.DatabaseURL)

	var catalogSource source.Source
	if cfg.SheetID != "" && cfg.GoogleCredsFile != "" {
		raw, err := os.ReadFile(cfg.GoogleCredsFile)
		if err != nil {
			logger.Warn("sheet source disabled", "error", err)
		} else {
			catalogSource, err = source.NewSheetsSource(ctx, source.SheetsConfig{
				SpreadsheetID:   cfg.SheetID,
				Range:           cfg.SheetRange,
				CredentialsJSON: raw,
			})
			if err != nil {
				logger.Warn("sheet source disabled", "error", err)
			}
		}
	}

	stockRepo := stockpostgres.NewRepository()
	stockSvc := stock.NewService(stockRepo)
	billingSvc := billing.NewService(billingpostgres.NewRepository(database.Pool, stockRepo))
	productSvc := product.NewService(productpostgres.NewRepository(database.Pool, stockRepo), catalogCache)
	importSvc := product.NewImportService(productpostgres.NewImportWriter())

	shortGen, err := shortener.NewGenerator()
	if err != nil {
		return fmt.Errorf("init shortener generator: %w", err)
	}
	shortenerSvc := shortener.NewService(shortenerpostgres.NewRepository(database.Pool, shortGen), cfg.ShortBaseURL)

	worker := jobs.NewWorker(database.Pool, logger)
	worker.Register("sheet.import", func(jobCtx context.Context, job jobs.Job) (any, error) {
		if catalogSource == nil {
			return nil, errors.New("sheet source is not configured")
		}
		return source.Import(jobCtx, database.Pool, job.TenantID, catalogSource, source.Options{
			MinRows:    cfg.ImportMinRows,
			MaxDropPct: cfg.ImportMaxDropPct,
			Importer:   importSvc,
		})
	})
	worker.Register("stock.reconcile", func(jobCtx context.Context, job jobs.Job) (any, error) {
		drift, err := stockSvc.Reconcile(jobCtx, database.Pool, job.TenantID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"drift": len(drift), "rows": drift}, nil
	})
	worker.Register("folios.reclaim", func(jobCtx context.Context, job jobs.Job) (any, error) {
		reclaimed, err := billingSvc.ReclaimExpired(jobCtx, job.TenantID)
		if err != nil {
			return nil, err
		}
		return map[string]int{"reclaimed": reclaimed}, nil
	})
	worker.Register("cache.purge", func(jobCtx context.Context, job jobs.Job) (any, error) {
		catalogCache.Invalidate(job.TenantID)
		tag := "tenant:" + job.TenantID.String()
		if err := jobs.PurgeTags(jobCtx, cfg.CloudflareZoneID, cfg.CloudflareToken, []string{tag}); err != nil {
			return nil, err
		}
		return map[string]string{"status": "ok", "tag": tag}, nil
	})
	goWorkers := workers.New(workers.Options{Logger: logger})
	worker.Register("images.optimize", goWorkers.ImagesOptimize)
	worker.Register("google.health", goWorkers.GoogleHealth)
	worker.Register("listing.generate", jobs.NodeHandler("scripts/listings-batch.ts", 15*time.Minute))

	go worker.Run(ctx)
	go jobs.NewScheduler(database.Pool, logger).Run(ctx)

	server := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpapi.New(httpapi.Deps{
			Logger:         logger,
			DB:             database,
			Pool:           database.Pool,
			Auth:           auth.NewService(authpostgres.NewStore(database.Pool)),
			Catalog:        catalogCache,
			Products:       productSvc,
			Billing:        billingSvc,
			Stock:          stockSvc,
			Shortener:      shortenerSvc,
			TenantID:       tenantID,
			TenantSlug:     cfg.TenantSlug,
			SecureCookie:   cfg.IsProduction(),
			TrustedProxies: cfg.TrustedProxies,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	serverErr := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", cfg.HTTPAddr, "env", cfg.Env)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	select {
	case err := <-serverErr:
		return err
	case <-ctx.Done():
		logger.Info("shutdown requested")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return err
	}
	return nil
}
