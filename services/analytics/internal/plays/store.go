// Package plays is every play there has been, in ClickHouse, and how many that
// is (ADR-0030).
package plays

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

	"github.com/urakovulugbek2006/earshot/pkg/plays"
)

// Store speaks to ClickHouse over HTTP, which is all of it that one insert and
// one question need.
type Store struct {
	base, user, password, db string
	http                     *http.Client
}

func NewStore(base, user, password, db string) *Store {
	return &Store{base, user, password, db, &http.Client{Timeout: 5 * time.Second}}
}

// Prepare makes the database and its table, if they are not there.
func (s *Store) Prepare(ctx context.Context) error {
	if _, err := s.run(ctx, `create database if not exists {db:Identifier}`, nil, url.Values{"param_db": {s.db}, "database": {""}}); err != nil {
		return err
	}
	// Plays arrive at least once. Rows with the same key become one, at some
	// point, and `final` in the question is for those that have not yet. The
	// track comes first in the key because it is what is asked about: by time,
	// every count would read everything.
	_, err := s.run(ctx, `create table if not exists play_events (
		event_id UUID,
		track_id UUID,
		user_id  UUID,
		room_id  Nullable(UUID),
		heard_at DateTime64(3, 'UTC')
	) engine = ReplacingMergeTree order by (track_id, event_id)`, nil, nil)
	return err
}

func (s *Store) Add(ctx context.Context, events []plays.Event) error {
	var rows bytes.Buffer
	enc := json.NewEncoder(&rows)
	for _, e := range events {
		row := map[string]any{"event_id": e.ID, "track_id": e.TrackID, "user_id": e.UserID, "heard_at": e.HeardAt.UTC()}
		if e.RoomID != "" {
			row["room_id"] = e.RoomID
		}
		if err := enc.Encode(row); err != nil {
			return err
		}
	}
	_, err := s.run(ctx, `insert into play_events format JSONEachRow`, &rows,
		url.Values{"date_time_input_format": {"best_effort"}})
	return err
}

// Count is how many times each of these tracks has been played. One that never
// was is not in it.
func (s *Store) Count(ctx context.Context, tracks []string) (map[string]int64, error) {
	out, err := s.run(ctx, `select track_id, count() as plays from play_events final
		 where track_id in {tracks:Array(UUID)} group by track_id format JSONEachRow`, nil,
		url.Values{
			"param_tracks": {"['" + strings.Join(tracks, "','") + "']"},
			"output_format_json_quote_64bit_integers": {"0"},
		})
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int64, len(tracks))
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var row struct {
			Track string `json:"track_id"`
			Plays int64  `json:"plays"`
		}
		if err := dec.Decode(&row); errors.Is(err, io.EOF) {
			return counts, nil
		} else if err != nil {
			return nil, err
		}
		counts[row.Track] = row.Plays
	}
}

func (s *Store) run(ctx context.Context, query string, data io.Reader, with url.Values) ([]byte, error) {
	// The query goes in the address when there is data, and the data in the body.
	ask := url.Values{"database": {s.db}, "query": {query}}
	for k, v := range with {
		ask[k] = v
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.base, "/")+"/?"+ask.Encode(), data)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-ClickHouse-User", s.user)
	req.Header.Set("X-ClickHouse-Key", s.password)
	res, err := s.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("clickhouse answered %d: %.300s", res.StatusCode, out)
	}
	return out, nil
}
