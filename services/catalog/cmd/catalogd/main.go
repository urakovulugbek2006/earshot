// Command catalogd is catalog-svc: artists, albums, tracks, and the uploads
// that become them. Reachable only from inside the cluster.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/urakovulugbek2006/earshot/pkg/storage"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/api"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, need("DATABASE_URL"))
	if err != nil {
		die(err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		// Fail at start rather than on the first request. A service that
		// accepts traffic it cannot serve is worse than one that is down.
		die(fmt.Errorf("the database is not answering: %w", err))
	}

	media, err := storage.NewFilesystem(env("MEDIA_ROOT", "./media"))
	if err != nil {
		die(err)
	}

	addr := ":" + env("PORT", "4003")
	srv := &http.Server{
		Addr:              addr,
		Handler:           api.New(store.New(pool), media).Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		// Generous: this endpoint accepts audio files, and a slow phone
		// uploading 80 MB is a normal client rather than an attack.
		ReadTimeout:  10 * time.Minute,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		<-ctx.Done()
		// Let requests in flight finish. Cutting an upload off mid-body
		// leaves an object with no row, which is the rubbish this service
		// works to avoid.
		shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	fmt.Printf("catalogd listening on %s\n", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		die(err)
	}
	fmt.Println("catalogd stopped")
}

func need(name string) string {
	v := os.Getenv(name)
	if v == "" {
		die(fmt.Errorf("%s is not set. See docs/10-local-setup.md", name))
	}
	return v
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func die(err error) {
	fmt.Fprintf(os.Stderr, "catalogd: %v\n", err)
	os.Exit(1)
}
