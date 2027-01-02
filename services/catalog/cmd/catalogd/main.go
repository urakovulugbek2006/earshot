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

	"github.com/urakovulugbek2006/earshot/pkg/meili"
	"github.com/urakovulugbek2006/earshot/pkg/metrics"
	"github.com/urakovulugbek2006/earshot/pkg/sign"
	"github.com/urakovulugbek2006/earshot/pkg/storage"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/api"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/review"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/search"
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

	// Playback tickets are signed here (ADR-0021), with the secret mediad
	// verifies with. Required at start rather than at the first play: a
	// service that accepts traffic it cannot serve is worse than one down.
	secret := need("MEDIA_SIGNING_SECRET")
	if len(secret) < 32 {
		die(fmt.Errorf("MEDIA_SIGNING_SECRET must be at least 32 characters"))
	}

	// Asked for and not assumed. Left out it would have to mean everybody or
	// nobody, and either is a surprise to whoever forgot it.
	uploaders, err := api.ParseUploaders(need("UPLOADERS"))
	if err != nil {
		die(fmt.Errorf("UPLOADERS: %w", err))
	}

	// Left out it is nobody, which is the safe one to forget. But then there has to
	// be somewhere to review what they send, or it waits for ever.
	var trusted api.Uploaders
	if ids := os.Getenv("TRUSTED_UPLOADERS"); ids != "" {
		if trusted, err = api.ParseUploaders(ids); err != nil {
			die(fmt.Errorf("TRUSTED_UPLOADERS: %w", err))
		}
	}
	reviewAt := os.Getenv("REVIEW_ADDR")
	if reviewAt == "" && !trusted.Everyone() {
		die(errors.New("uploads are going to be reviewed, and REVIEW_ADDR does not say where"))
	}

	catalogue := store.New(pool)
	handler := api.New(catalogue, media)
	handler.GenresFor = 10 * time.Second
	handler.Signing = []byte(secret)
	handler.Uploaders = uploaders
	handler.Trusted = trusted
	handler.MediaBase = env("MEDIA_URL", "http://127.0.0.1:4002")

	go handler.Sweep(ctx, time.Hour, func(err error) {
		fmt.Fprintln(os.Stderr, "catalogd: sweeping:", err)
	})

	// Without an engine everything but searching works. What there would have
	// been to index waits in the outbox, and is there when one is.
	if url := os.Getenv("MEILI_URL"); url != "" {
		reg := metrics.NewRegistry()
		client := meili.New(url, os.Getenv("MEILI_MASTER_KEY"))
		handler.Search = &search.Finder{Store: catalogue, Client: client}
		go search.Relay(pool, client).Run(ctx, reg)
		go func() {
			// Its own name and not METRICS_ADDR, which is sociald's: one .env
			// serves both, and the second to start would find the port taken.
			if err := metrics.Serve(ctx, env("CATALOG_METRICS_ADDR", "127.0.0.1:9403"), reg); err != nil {
				fmt.Fprintln(os.Stderr, "catalogd: metrics:", err)
			}
		}()
	}

	if reviewAt != "" {
		moderators, err := review.ParseModerators(need("MODERATORS"))
		if err != nil {
			die(fmt.Errorf("MODERATORS: %w", err))
		}
		desk := review.Handler{
			Store: catalogue, Moderators: moderators, Media: handler.MediaBase,
			Listen: func(key string) string { return handler.PlaylistURL(key, sign.ExpiryFor(time.Now())) },
		}
		// Without it nothing new is published, and nobody would notice from here.
		go func() {
			srv := &http.Server{Addr: reviewAt, Handler: desk.Routes(),
				ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
			die(fmt.Errorf("reviewing: %w", srv.ListenAndServe()))
		}()
		fmt.Printf("catalogd reviewing on %s\n", reviewAt)
	}

	addr := ":" + env("PORT", "4003")
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler.Routes(),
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
