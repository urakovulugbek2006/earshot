// Command sociald serves rooms: the REST half behind the BFF, and the sync
// socket the browser connects to directly (ADR-0022).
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
	"github.com/urakovulugbek2006/earshot/pkg/plays"

	"github.com/urakovulugbek2006/earshot/services/social/internal/api"
	"github.com/urakovulugbek2006/earshot/services/social/internal/library"
	"github.com/urakovulugbek2006/earshot/services/social/internal/rooms"
	"github.com/urakovulugbek2006/earshot/services/social/internal/store"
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
		die(fmt.Errorf("the database is not answering: %w", err))
	}

	secret := need("ROOM_TICKET_SECRET")
	if len(secret) < 32 {
		die(errors.New("ROOM_TICKET_SECRET must be at least 32 characters"))
	}

	// Metrics on a port of their own, because this service's main port is
	// public: the browser opens the sync socket on it directly (ADR-0022).
	// /metrics there would publish the room count and listener count to
	// anyone who asked.
	reg := metrics.NewRegistry()

	// One pod keeps its rooms in memory; with REDIS_URL they are shared, and a
	// second pod can serve the same room. A Redis that is configured and does
	// not answer at start is a mistake to be told about now. One that goes
	// away later is survived: the room degrades to this pod and the failures
	// are counted (earshot_room_backplane_errors_total).
	var bp rooms.Backplane = rooms.NewLocalBackplane()
	backplane := "memory (one pod)"
	if url := os.Getenv("REDIS_URL"); url != "" {
		shared, err := rooms.NewRedisBackplane(rooms.RedisConfig{URL: url, Pod: os.Getenv("POD_NAME")})
		if err != nil {
			die(err)
		}
		bp, backplane = shared, "redis, pod "+shared.Pod()
	}
	hub := rooms.NewHubWith(rooms.NewClock(), rooms.NewMetrics(reg), bp)
	defer hub.Close() //nolint:errcheck
	go hub.Janitor(ctx)
	metricsAddr := env("METRICS_ADDR", "127.0.0.1:9404")
	go func() {
		if err := metrics.Serve(ctx, metricsAddr, reg); err != nil {
			// Not fatal. A service that refuses to serve music because
			// nobody can scrape it has its priorities backwards.
			fmt.Fprintln(os.Stderr, "sociald: metrics:", err)
		}
	}()

	handler := api.New(store.New(pool), hub)
	handler.Ticket = []byte(secret)
	handler.SocketURL = env("SOCIAL_PUBLIC_URL", "ws://127.0.0.1:4004")
	// The browser runs on the web app's origin, not this one.
	handler.AllowedOrigins = []string{env("WEB_ORIGIN", "127.0.0.1:3000"), "localhost:3000"}

	// Its own connections, so that a slow playlist query cannot leave a room
	// waiting for one (ADR-0018, and the bulkhead in docs/05).
	libraryPool, err := pgxpool.New(ctx, need("DATABASE_URL"))
	if err != nil {
		die(err)
	}
	defer libraryPool.Close()
	routes := handler.Routes()
	shelves := library.New(libraryPool)
	if url := os.Getenv("MEILI_URL"); url != "" {
		shelves.Search = meili.New(url, os.Getenv("MEILI_MASTER_KEY"))
		go library.Relay(libraryPool, shelves.Search).Run(ctx, reg)
	}
	shelves.Mount(routes)
	// Without analytics-svc nothing is counted yet. What there would have been
	// to count waits in the outbox.
	if url := os.Getenv("ANALYTICS_URL"); url != "" {
		go (&plays.Relay{Pool: libraryPool, Table: store.Outbox, URL: url}).Run(ctx, reg)
	}

	addr := ":" + env("PORT", "4004")
	srv := &http.Server{
		Addr:              addr,
		Handler:           routes,
		ReadHeaderTimeout: 5 * time.Second,
		// No ReadTimeout and no WriteTimeout: they apply to the whole
		// connection, and a WebSocket is meant to stay open for hours. The
		// socket handler does its own deadlines per read and per write,
		// which is where they belong.
		IdleTimeout: 120 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	fmt.Printf("sociald listening on %s, metrics on %s, rooms in %s\n", addr, metricsAddr, backplane)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		die(err)
	}
	fmt.Println("sociald stopped")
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
	fmt.Fprintln(os.Stderr, "sociald:", err)
	os.Exit(1)
}
