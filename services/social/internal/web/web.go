// Package web is what the two halves of social-svc answer HTTP with. The
// halves share nothing else (ADR-0018), so that one of them can move out.
package web

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

func Fail(w http.ResponseWriter, status int, code, title string, detail ...string) {
	p := problem{
		Type:  "https://earshot.app/problems/" + strings.ReplaceAll(code, "_", "-"),
		Title: title, Status: status, Code: code,
	}
	if len(detail) > 0 {
		p.Detail = detail[0]
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Caller is the user the BFF says this is. No token is verified here: the
// BFF established the identity and this service is not reachable from a
// browser (docs/09-threat-model.md, boundary 3).
func Caller(r *http.Request) (string, bool) {
	id, err := uuid.Parse(r.Header.Get("X-Earshot-User"))
	return id.String(), err == nil
}
