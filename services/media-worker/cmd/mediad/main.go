// Command mediad serves transcoded audio to signed URLs.
//
// In production this sits behind Caddy and, later, a CDN. The signature is
// checked here rather than at the edge so that moving the cache around does
// not move the access control.
package main

import (
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/mediad"
	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/storage"
)

func main() {
	root := env("MEDIA_ROOT", "./media")
	addr := ":" + env("PORT", "4002")

	secret := os.Getenv("MEDIA_SIGNING_SECRET")
	if len(secret) < 32 {
		// Short secret, offline-forgeable signatures, and nothing would
		// report it until someone had already minted their own links.
		fmt.Fprintln(os.Stderr, "MEDIA_SIGNING_SECRET must be at least 32 characters")
		os.Exit(1)
	}

	store, err := storage.NewFilesystem(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mediad: %v\n", err)
		os.Exit(1)
	}

	mux := http.NewServeMux()
	mux.Handle(mediad.Prefix, mediad.New(store, []byte(secret)))
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, `{"ok":true}`)
	})

	srv := &http.Server{
		Addr:    addr,
		Handler: mux,
		// Defaults are no timeouts at all, which is how a slow client holds
		// a connection open for as long as it likes.
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	fmt.Printf("mediad serving %s on %s\n", root, addr)
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintf(os.Stderr, "mediad: %v\n", err)
		os.Exit(1)
	}
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
