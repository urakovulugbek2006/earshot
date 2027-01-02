// Package web is how the Go services read a request from the BFF and answer it.
package web

import (
	"encoding/json"
	"net/http"
	"strconv"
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

// Invalid is a mistake in the request, in words for whoever made it.
type Invalid string

func (e Invalid) Error() string { return string(e) }

func IsUUID(s string) bool {
	// Length too: uuid.Parse also takes the braced and the urn: spellings,
	// which would then not equal the one the database hands back.
	_, err := uuid.Parse(s)
	return err == nil && len(s) == 36
}

// A full queue of 500 track ids, said twice: in order, and by artist.
const maxBody = 64 << 10

func Read(w http.ResponseWriter, r *http.Request, into any) error {
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(into) != nil {
		return Invalid("That could not be read")
	}
	return nil
}

// Done answers that something was done, if it was.
func Done(w http.ResponseWriter, err error) error {
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func Limit(r *http.Request) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return 20, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 100 {
		return 0, Invalid("limit is a number between 1 and 100")
	}
	return n, nil
}
