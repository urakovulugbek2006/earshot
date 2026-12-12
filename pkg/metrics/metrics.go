// Package metrics serves a service's Prometheus endpoint.
//
// On its own port, and that is the point. The sync socket's port is public
// -- the browser connects to it directly (ADR-0022) -- and /metrics on a
// public port tells anybody who asks how many people are listening, how many
// rooms exist and how well the service is coping. None of that is secret
// exactly, and all of it is reconnaissance. So metrics listen on a second
// address, bound to the loopback or the cluster network, where Prometheus
// can reach them and the internet cannot.
package metrics

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// NewRegistry returns a registry with the Go runtime and process collectors
// already in it.
//
// A fresh registry rather than prometheus.DefaultRegisterer: a global means
// two tests in one process fight over the same counters, and a counter that
// carries over between tests is a counter whose assertions are nonsense.
func NewRegistry() *prometheus.Registry {
	reg := prometheus.NewRegistry()
	// Heap, goroutines, GC pauses, open file descriptors, CPU. Almost free,
	// and the first thing anybody wants when a service misbehaves -- a
	// goroutine leak in the socket layer shows up here and nowhere else.
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return reg
}

// Serve runs the metrics endpoint until ctx is cancelled.
//
// Blocks, so callers run it in a goroutine. A failure here must not take the
// service down: a process that refuses to serve music because nobody can
// scrape it has its priorities backwards.
func Serve(ctx context.Context, addr string, reg *prometheus.Registry) error {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{
		// A broken collector should show up in the scrape, not in a 500 that
		// hides every other metric with it.
		ErrorHandling: promhttp.ContinueOnError,
	}))
	// Liveness, separately from the service's own /health: this says the
	// process is up, not that it is doing its job.
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
