// Command playbackd keeps the queue, where somebody is in it, and what they
// played lately. Behind the BFF, like everything that is not a socket.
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

	"github.com/urakovulugbek2006/earshot/pkg/metrics"
	"github.com/urakovulugbek2006/earshot/pkg/plays"
	"github.com/urakovulugbek2006/earshot/services/playback/internal/queue"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	url := os.Getenv("DATABASE_URL")
	if url == "" {
		die(errors.New("DATABASE_URL is not set. See docs/10-local-setup.md"))
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		die(err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		die(fmt.Errorf("the database is not answering: %w", err))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	queue.New(pool).Mount(mux)

	// Without analytics-svc nothing is counted yet. What there would have been
	// to count waits in the outbox.
	if url := os.Getenv("ANALYTICS_URL"); url != "" {
		reg := metrics.NewRegistry()
		go (&plays.Relay{Pool: pool, Table: queue.Outbox, URL: url}).Run(ctx, reg)
		addr := os.Getenv("PLAYBACK_METRICS_ADDR")
		if addr == "" {
			addr = "127.0.0.1:9405"
		}
		go func() {
			if err := metrics.Serve(ctx, addr, reg); err != nil {
				fmt.Fprintln(os.Stderr, "playbackd: metrics:", err)
			}
		}()
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "4005"
	}
	srv := &http.Server{
		Addr: ":" + port, Handler: mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	fmt.Printf("playbackd listening on %s\n", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		die(err)
	}
	fmt.Println("playbackd stopped")
}

func die(err error) {
	fmt.Fprintln(os.Stderr, "playbackd:", err)
	os.Exit(1)
}
