// Command analyticsd keeps every play and counts them. Behind the BFF, and
// nothing that somebody is waiting to hear depends on it.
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

	"github.com/urakovulugbek2006/earshot/services/analytics/internal/plays"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store := plays.NewStore(need("CLICKHOUSE_URL"), need("CLICKHOUSE_USER"), need("CLICKHOUSE_PASSWORD"), need("CLICKHOUSE_DB"))
	if err := store.Prepare(ctx); err != nil {
		die(fmt.Errorf("clickhouse is not ready: %w", err))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	plays.New(store).Mount(mux)

	port := os.Getenv("PORT")
	if port == "" {
		port = "4006"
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

	fmt.Printf("analyticsd listening on %s\n", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		die(err)
	}
	fmt.Println("analyticsd stopped")
}

func need(name string) string {
	v := os.Getenv(name)
	if v == "" {
		die(fmt.Errorf("%s is not set. See docs/10-local-setup.md", name))
	}
	return v
}

func die(err error) {
	fmt.Fprintln(os.Stderr, "analyticsd:", err)
	os.Exit(1)
}
