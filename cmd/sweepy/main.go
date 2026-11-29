// Command sweepy runs the Sweepy Notes service.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"sweepy/internal/config"
	"sweepy/internal/database"
	"sweepy/internal/notes"
	"sweepy/internal/server"
	"sweepy/web"
)

// lockWait lets a previous copy finish its graceful shutdown.
const lockWait = 40 * time.Second

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		slog.Error("service stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	command := strings.Join(args, " ")
	if command != "" && command != "close-all" && command != "status" {
		return errors.New("usage: sweepy [close-all | status]")
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	if command == "status" {
		// The report alone goes to the standard output.
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
		return status(ctx, cfg, os.Stdout)
	}
	closeAll := command == "close-all"
	if err := checkContentDir(cfg.ContentDir); err != nil {
		return err
	}
	pool, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	wait := lockWait
	if closeAll {
		wait = 0 // the operator must stop the service first
	}
	lock, err := database.Acquire(ctx, pool, wait)
	if err != nil {
		return err
	}
	defer lock.Release()
	if err := database.Migrate(ctx, pool); err != nil {
		return err
	}
	service, err := notes.New(pool, notes.Options{
		ContentDir: cfg.ContentDir,
		Quota:      cfg.StorageQuota,
		MinFree:    cfg.StorageMinFree,
	})
	if err != nil {
		return err
	}
	if closeAll {
		closed, err := service.CloseAll(ctx)
		slog.Info("available notes closed", "count", closed)
		return err
	}
	return runService(ctx, cfg, service, lock)
}

func runService(ctx context.Context, cfg config.Config, service *notes.Service, lock *database.Lock) error {
	publicSite, err := web.Site("public")
	if err != nil {
		return err
	}
	createSite, err := web.Site("create")
	if err != nil {
		return err
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var background sync.WaitGroup
	defer background.Wait()
	defer stop()
	background.Go(func() { service.RunCleanup(ctx) })

	opt := server.Options{
		Notes:          service,
		PublicBaseURL:  cfg.PublicBaseURL,
		CreateBaseURL:  cfg.CreateBaseURL,
		DefaultTTL:     cfg.DefaultTTL,
		CreateNetworks: cfg.CreateNetworks,
		TrustedProxies: cfg.TrustedProxies,
		CreateRate:     cfg.CreateRate,
		PublicRate:     cfg.PublicRate,
		MaxUploads:     cfg.MaxUploads,
	}
	if cfg.OpenCreate {
		slog.Warn("CREATE_ACCESS is public: anyone can create notes")
		if len(cfg.CreateNetworks) > 0 {
			slog.Warn("CREATE_ALLOWED_NETWORKS is not used when CREATE_ACCESS is public")
		}
		return serve(ctx, lock.Lost(), server.New(cfg.PublicListenAddr, server.Open(publicSite, createSite, opt)))
	}
	if len(cfg.CreateNetworks) == 0 {
		slog.Warn("CREATE_ALLOWED_NETWORKS is empty: nobody can create notes")
	}
	return serve(ctx, lock.Lost(),
		server.New(cfg.PublicListenAddr, server.Public(publicSite, opt)),
		server.New(cfg.CreateListenAddr, server.Create(createSite, opt)),
	)
}

// status prints a report for monitoring and fails when there are problems. It neither takes the
// lock nor changes anything, so it may run next to the service.
func status(ctx context.Context, cfg config.Config, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	pool, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	running, err := database.Locked(ctx, pool)
	if err != nil {
		return err
	}
	service, err := notes.New(pool, notes.Options{
		ContentDir: cfg.ContentDir,
		Quota:      cfg.StorageQuota,
		MinFree:    cfg.StorageMinFree,
	})
	if err != nil {
		return err
	}
	report, err := service.Report(ctx)
	if err != nil {
		return err
	}
	if !running {
		report.Problems = append(report.Problems, "not_running")
	}
	if err := json.NewEncoder(out).Encode(struct {
		Running bool `json:"running"`
		notes.Report
	}{running, report}); err != nil {
		return err
	}
	if len(report.Problems) > 0 {
		return errors.New("problems: " + strings.Join(report.Problems, ", "))
	}
	return nil
}

func checkContentDir(dir string) error {
	f, err := os.CreateTemp(dir, ".write-check-*")
	if err != nil {
		return fmt.Errorf("CONTENT_DIR is not writable: %w", err)
	}
	return errors.Join(f.Close(), os.Remove(f.Name()))
}

// serve opens all listeners first, so a busy port stops the service before it accepts requests.
func serve(ctx context.Context, lockLost <-chan struct{}, servers ...*http.Server) error {
	listeners := make([]net.Listener, 0, len(servers))
	for _, s := range servers {
		l, err := net.Listen("tcp", s.Addr)
		if err != nil {
			for _, open := range listeners {
				open.Close()
			}
			return err
		}
		listeners = append(listeners, l)
	}
	failed := make(chan error, len(servers))
	for i, s := range servers {
		slog.Info("listening", "addr", listeners[i].Addr().String())
		go func() {
			if err := s.Serve(listeners[i]); !errors.Is(err, http.ErrServerClosed) {
				failed <- err
			}
		}()
	}

	var errs []error
	select {
	case <-ctx.Done():
	case <-lockLost:
		errs = append(errs, errors.New("database lock is lost"))
	case err := <-failed:
		errs = append(errs, err)
	}
	slog.Info("shutting down")
	shutdownCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	// At the same time: otherwise one listener would accept requests while the other drains.
	results := make(chan error, len(servers))
	for _, s := range servers {
		go func() { results <- errors.Join(s.Shutdown(shutdownCtx), s.Close()) }()
	}
	for range servers {
		errs = append(errs, <-results)
	}
	return errors.Join(errs...)
}
