// Package meili is a search index and how a service keeps one in step with its
// own tables (ADR-0027).
package meili

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrUnavailable is any reason there is no answer: down, slow, or still being
// filled for the first time. To whoever is searching they are the same.
var ErrUnavailable = errors.New("meili: search is not answering")

var errNoIndex = errors.New("meili: no such index")

type Client struct {
	base, key string
	http      *http.Client
	// Prefix goes before every index name, so that tests which share a server
	// do not share an index.
	Prefix string
}

func New(base, key string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), key: key, http: &http.Client{Timeout: 5 * time.Second}}
}

// Doc is something to be found: an id, and what it can be found by. Nothing is
// ever read back but the id.
type Doc map[string]any

// Query asks one index. Text is folded here, so that no caller can forget.
type Query struct {
	Index, Text string
	// Filter is in the engine's own language. Nothing anybody typed goes in it.
	Filter string
	Limit  int
}

// Search returns the ids found by each query, best first.
func (c *Client) Search(ctx context.Context, queries ...Query) ([][]string, error) {
	out := make([][]string, len(queries))
	ask := make([]map[string]any, len(queries))
	for i, q := range queries {
		text := Fold(q.Text)
		if text == "" {
			// The engine answers nothing with everything.
			return out, nil
		}
		ask[i] = map[string]any{"indexUid": c.Prefix + q.Index, "q": text, "limit": q.Limit,
			"attributesToRetrieve": []string{"id"}}
		if q.Filter != "" {
			ask[i]["filter"] = q.Filter
		}
	}
	// Somebody is looking at the screen. An answer after this is no answer.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var got struct {
		Results []struct {
			Hits []struct {
				ID string `json:"id"`
			} `json:"hits"`
		} `json:"results"`
	}
	if err := c.call(ctx, http.MethodPost, "/multi-search", map[string]any{"queries": ask}, &got); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if len(got.Results) != len(queries) {
		return nil, fmt.Errorf("%w: %d answers to %d queries", ErrUnavailable, len(got.Results), len(queries))
	}
	for i, r := range got.Results {
		for _, h := range r.Hits {
			out[i] = append(out[i], h.ID)
		}
	}
	return out, nil
}

// exists says whether an index has been made.
func (c *Client) exists(ctx context.Context, index string) (bool, error) {
	err := c.call(ctx, http.MethodGet, "/indexes/"+url.PathEscape(c.Prefix+index), nil, nil)
	if errors.Is(err, errNoIndex) {
		return false, nil
	}
	return err == nil, err
}

// create makes an index that is searched by these fields, the first of them
// counting for most, and can be narrowed by the filters.
//
// By way of its settings, which makes the index if there is none. Made first
// and set up second, one whose setting up failed would look finished.
func (c *Client) create(ctx context.Context, index string, fields, filters []string) error {
	return c.write(ctx, http.MethodPatch, index, "/settings", map[string]any{
		"searchableAttributes": fields,
		"filterableAttributes": filters,
		"displayedAttributes":  []string{"id"},
		// Counted on the word as typed. The engine's own 5 and 9 forgive
		// "qurltoi" nothing, and that is a name of eight letters with two
		// mistakes, which docs/08 says is found.
		"typoTolerance": map[string]any{
			"minWordSizeForTypos": map[string]int{"oneTypo": 4, "twoTypos": 7},
		},
	})
}

func (c *Client) put(ctx context.Context, index string, docs []Doc) error {
	if len(docs) == 0 {
		return nil
	}
	return c.write(ctx, http.MethodPut, index, "/documents?primaryKey=id", docs)
}

func (c *Client) remove(ctx context.Context, index string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return c.write(ctx, http.MethodPost, index, "/documents/delete-batch", ids)
}

// Drop deletes an index. For tests.
func (c *Client) Drop(ctx context.Context, index string) error {
	return c.write(ctx, http.MethodDelete, index, "", nil)
}

// write asks for a change and waits until it has been made. The server answers
// at once that it will get to it, which is not the same as having done it: a
// refused document is only ever mentioned in the task.
func (c *Client) write(ctx context.Context, method, index, path string, body any) error {
	var task struct {
		UID    int    `json:"taskUid"`
		Status string `json:"status"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := c.call(ctx, method, "/indexes/"+url.PathEscape(c.Prefix+index)+path, body, &task); err != nil {
		return err
	}
	uid := task.UID
	for wait := 5 * time.Millisecond; ; wait = min(2*wait, 250*time.Millisecond) {
		if err := c.call(ctx, http.MethodGet, fmt.Sprintf("/tasks/%d", uid), nil, &task); err != nil {
			return err
		}
		switch task.Status {
		case "succeeded":
			return nil
		case "failed", "canceled":
			why := task.Status
			if task.Error != nil {
				why = task.Error.Message
			}
			return fmt.Errorf("meili: %s %s: %s", method, index, why)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (c *Client) call(ctx context.Context, method, path string, body, into any) error {
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		var p struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 4<<10)).Decode(&p)
		if p.Code == "index_not_found" {
			return errNoIndex
		}
		return fmt.Errorf("meili: %s %s: %d %s", method, path, res.StatusCode, p.Message)
	}
	if into == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(into)
}
