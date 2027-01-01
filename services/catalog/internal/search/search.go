// Package search finds tracks, artists and albums.
//
// The index only ever answers with ids. What is shown for them is read from
// the catalogue, so an index that is a few seconds behind, or was not told
// that a track was withdrawn, can miss something but cannot show anything
// that is not so (ADR-0027).
package search

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/urakovulugbek2006/earshot/pkg/meili"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
)

const (
	tracks  = "tracks_v2"
	artists = "artists_v2"
	albums  = "albums_v2"
)

func Relay(pool *pgxpool.Pool, client *meili.Client) *meili.Relay {
	return &meili.Relay{
		Pool: pool, Client: client,
		Outbox: "catalog.outbox_events", Aggregate: "track",
		Indexes: map[string][]string{
			tracks:  {"title", "artists", "album"},
			artists: {"name"},
			albums:  {"title", "artist"},
		},
		Filters: []string{"genres"},
		All:     `select t.id from catalog.tracks t where ` + store.Playable,
		Project: func(ctx context.Context, ids []string) ([]meili.Change, error) { return project(ctx, pool, ids) },
	}
}

// project looks at the tracks, and at the artists and albums whose only way of
// being found may just have come or gone with them.
func project(ctx context.Context, pool *pgxpool.Pool, ids []string) ([]meili.Change, error) {
	// Each query answers with an id, whether it is to be found, by what, and
	// the ids of its genres: an artist or an album has those of its tracks.
	read := func(index, sql string, doc func(text []string) meili.Doc) (meili.Change, error) {
		c := meili.Change{Index: index}
		rows, err := pool.Query(ctx, sql, ids)
		if err != nil {
			return c, err
		}
		var id string
		var found bool
		var text, genres []string
		_, err = pgx.ForEachRow(rows, []any{&id, &found, &text, &genres}, func() error {
			if !found {
				c.Remove = append(c.Remove, id)
				return nil
			}
			for i := range text {
				text[i] = meili.Fold(text[i])
			}
			d := doc(text)
			d["id"], d["genres"] = id, genres
			c.Put = append(c.Put, d)
			return nil
		})
		return c, err
	}

	t, err := read(tracks, `
		select t.id::text, `+store.Playable+`, array[t.title, al.title]::text[] || array(
		         select ar.name from catalog.track_artists ta join catalog.artists ar on ar.id = ta.artist_id
		          where ta.track_id = t.id order by ta.role = 'primary' desc)::text[],
		       array(select tag_id::text from catalog.track_tags where track_id = t.id)
		  from catalog.tracks t join catalog.albums al on al.id = t.album_id
		 where t.id = any($1::uuid[])`,
		func(s []string) meili.Doc { return meili.Doc{"title": s[0], "album": s[1], "artists": s[2:]} })
	if err != nil {
		return nil, err
	}
	a, err := read(artists, `
		select ar.id::text, `+store.ArtistIsHeard+`, array[ar.name]::text[], array(
		         select distinct g.tag_id::text from catalog.track_tags g
		           join catalog.track_artists ta on ta.track_id = g.track_id
		           join catalog.tracks t on t.id = g.track_id
		          where ta.artist_id = ar.id and `+store.Playable+`)
		  from catalog.artists ar
		 where ar.id in (select artist_id from catalog.track_artists where track_id = any($1::uuid[]))`,
		func(s []string) meili.Doc { return meili.Doc{"name": s[0]} })
	if err != nil {
		return nil, err
	}
	// A single is an album of one, and finding it beside its only track would
	// say everything twice.
	al, err := read(albums, `
		select al.id::text, al.kind <> 'single' and `+store.AlbumIsHeard+`, array[al.title, ar.name]::text[], array(
		         select distinct g.tag_id::text from catalog.track_tags g
		           join catalog.tracks t on t.id = g.track_id
		          where t.album_id = al.id and `+store.Playable+`)
		  from catalog.albums al join catalog.artists ar on ar.id = al.artist_id
		 where al.id in (select album_id from catalog.tracks where id = any($1::uuid[]))`,
		func(s []string) meili.Doc { return meili.Doc{"title": s[0], "artist": s[1]} })
	return []meili.Change{t, a, al}, err
}

type Found struct {
	Tracks  []store.Track
	Artists []store.Artist
	Albums  []store.Album
}

type Finder struct {
	Store  *store.Store
	Client *meili.Client
}

// Find looks for text among one kind of thing, or among all of them if kind is
// empty. With a genre, only what has it: of artists and albums, those with a
// track that does.
func (f *Finder) Find(ctx context.Context, text, kind string, genre uuid.UUID, limit int) (Found, error) {
	filter := ""
	if genre != uuid.Nil {
		filter = `genres = "` + genre.String() + `"`
	}
	var queries []meili.Query
	for _, k := range []struct{ kind, index string }{{"track", tracks}, {"artist", artists}, {"album", albums}} {
		if kind == "" || kind == k.kind {
			queries = append(queries, meili.Query{Index: k.index, Text: text, Filter: filter, Limit: limit})
		}
	}
	var out Found
	ids, err := f.Client.Search(ctx, queries...)
	if err != nil {
		return out, err
	}
	for i, q := range queries {
		if len(ids[i]) == 0 {
			continue
		}
		switch q.Index {
		case tracks:
			var got []store.Track
			got, err = f.Store.TracksByID(ctx, ids[i])
			out.Tracks = ranked(ids[i], got, func(t store.Track) string { return t.ID })
		case artists:
			var got []store.Artist
			got, err = f.Store.ArtistsByID(ctx, ids[i])
			out.Artists = ranked(ids[i], got, func(a store.Artist) string { return a.ID })
		case albums:
			var got []store.Album
			got, err = f.Store.AlbumsByID(ctx, ids[i])
			out.Albums = ranked(ids[i], got, func(a store.Album) string { return a.ID })
		}
		if err != nil {
			return Found{}, err
		}
	}
	return out, nil
}

// ranked puts what the database returned back into the order it was found in.
func ranked[T any](ids []string, got []T, id func(T) string) []T {
	byID := make(map[string]T, len(got))
	for _, g := range got {
		byID[id(g)] = g
	}
	out := make([]T, 0, len(got))
	for _, i := range ids {
		if g, ok := byID[i]; ok {
			out = append(out, g)
		}
	}
	return out
}
