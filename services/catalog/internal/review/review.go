// Package review is where a moderator listens to what was uploaded and decides
// about it (ADR-0035).
//
// On an address of its own, which is never a public one: docs/08 has it that all
// of this is reachable only over WireGuard. So it is not a page of the web app
// and not behind the BFF, and it is plain HTML with no script.
package review

import (
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
)

// Moderators are names and the SHA-256 of their passwords.
type Moderators map[string][32]byte

// ParseModerators reads `name:password` with commas between them.
func ParseModerators(s string) (Moderators, error) {
	out := Moderators{}
	for _, one := range strings.Split(s, ",") {
		name, password, _ := strings.Cut(strings.TrimSpace(one), ":")
		// Neither is repeated in the error: it is going to be in a log.
		if name == "" || len(password) < 32 {
			return nil, errors.New("a moderator is name:password, and the password has at least 32 characters")
		}
		if _, twice := out[name]; twice {
			return nil, fmt.Errorf("there are two moderators called %q", name)
		}
		out[name] = sha256.Sum256([]byte(password))
	}
	return out, nil
}

// has takes as long for a name that is not there as for a wrong password.
func (m Moderators) has(name, password string) bool {
	want, known := m[name]
	got := sha256.Sum256([]byte(password))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1 && known
}

type Handler struct {
	Store      *store.Store
	Moderators Moderators
	// Listen is the address of a playlist that plays this key.
	Listen func(key string) string
	// The origin that is on.
	Media string
}

//go:embed page.html style.css
var files embed.FS

var page = template.Must(template.New("page.html").Funcs(template.FuncMap{
	"licence": func(r *store.Rights) store.Licence { return store.Licences[r.Licence] },
	"mmss": func(ms int64) string {
		s := (ms + 500) / 1000
		return fmt.Sprintf("%d:%02d", s/60, s%60)
	},
	"words":  func(s store.UploadStatus) string { return strings.ReplaceAll(string(s), "_", " ") },
	"at":     func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
	"exact":  func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) },
	"joined": func(s []string) string { return strings.Join(s, ", ") },
}).ParseFS(files, "page.html"))

// Routes is all of it. Nothing answers without a moderator's password, the style
// included.
func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", h.list)
	mux.HandleFunc("POST /uploads/{id}", h.judge)
	mux.Handle("GET /style.css", http.FileServerFS(files))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		head := w.Header()
		head.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; base-uri 'none'; "+
			"frame-ancestors 'none'; media-src "+h.Media+"; connect-src "+h.Media)
		// Not no-referrer: a browser then says "null" for where a form comes from.
		head.Set("Referrer-Policy", "same-origin")
		head.Set("X-Content-Type-Options", "nosniff")
		head.Set("Cache-Control", "no-store")

		name, password, _ := r.BasicAuth()
		if !h.Moderators.has(name, password) {
			head.Set("WWW-Authenticate", `Basic realm="Earshot review", charset="UTF-8"`)
			http.Error(w, "For moderators", http.StatusUnauthorized)
			return
		}
		// A browser sends the password along with a form on anybody's page.
		if r.Method == http.MethodPost {
			from, err := url.Parse(r.Header.Get("Origin"))
			if err != nil || from.Host != r.Host {
				http.Error(w, "That did not come from this page", http.StatusForbidden)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

type item struct {
	store.Case
	Listen string
	// What the search was, so that the answer to a form is where it was sent from.
	Query string
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	var cases []store.Case
	var waiting int
	var err error
	if query == "" {
		cases, waiting, err = h.Store.ToReview(r.Context())
	} else {
		cases, err = h.Store.LookUp(r.Context(), query)
	}
	if err != nil {
		log.Printf("catalogd: review: %v", err)
		http.Error(w, "Could not read that", http.StatusInternalServerError)
		return
	}
	items := make([]item, len(cases))
	for i, c := range cases {
		items[i] = item{Case: c, Query: query}
		if c.PlaylistKey != "" {
			items[i].Listen = h.Listen(c.PlaylistKey)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	name, _, _ := r.BasicAuth()
	if err := page.Execute(w, map[string]any{
		"Items": items, "Waiting": waiting, "Query": query, "Name": name,
	}); err != nil {
		log.Printf("catalogd: review: %v", err)
	}
}

func (h *Handler) judge(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	id, badID := uuid.Parse(r.PathValue("id"))
	seen, badTime := time.Parse(time.RFC3339Nano, r.PostFormValue("seen"))
	verdict, reason := r.PostFormValue("verdict"), strings.TrimSpace(r.PostFormValue("reason"))
	if badID != nil || badTime != nil || (verdict != "accept" && verdict != "refuse") {
		http.Error(w, "That is not a verdict", http.StatusUnprocessableEntity)
		return
	}
	if verdict == "refuse" && (reason == "" || utf8.RuneCountInString(reason) > 500 || !utf8.ValidString(reason)) {
		http.Error(w, "Say why, in up to 500 letters. Its uploader reads it.", http.StatusUnprocessableEntity)
		return
	}
	name, _, _ := r.BasicAuth()
	err := h.Store.Judge(r.Context(), id.String(), store.Verdict{
		Moderator: name, Accepted: verdict == "accept", Reason: reason, Seen: seen,
	})
	switch {
	case errors.Is(err, store.ErrChanged):
		http.Error(w, "It has changed since you opened the page. Go back, reload it and look again.", http.StatusConflict)
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "There is nothing to decide about that", http.StatusNotFound)
	case err != nil:
		log.Printf("catalogd: review: %v", err)
		http.Error(w, "Could not write that down. Nothing has changed.", http.StatusInternalServerError)
	default:
		back := "/"
		if q := r.PostFormValue("q"); q != "" {
			back += "?q=" + url.QueryEscape(q)
		}
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
}
