// Command worker turns an audio file into the HLS ladder and stores it.
//
// For now it is driven by hand. When Redpanda is reachable it grows a
// consumer and this stays as the way to run one file without a queue --
// which is what you want the first time something fails in production.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/sign"
	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/storage"
	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/transcode"
)

func main() {
	var (
		src     = flag.String("in", "", "the audio file to transcode")
		trackID = flag.String("track", "", "the track id it belongs to")
		root    = flag.String("store", "./media", "where to write (a directory, for now)")
		timeout = flag.Duration("timeout", 10*time.Minute, "give up after this long")
		link    = flag.String("link", "", "print a signed URL for this storage key and exit")
		base    = flag.String("base", "http://127.0.0.1:4002", "host to build the link against")
	)
	flag.Parse()

	// Handy on its own: the fastest way to check whether a track is actually
	// playable is to be handed a link to it.
	if *link != "" {
		secret := os.Getenv("MEDIA_SIGNING_SECRET")
		if len(secret) < 32 {
			fail(fmt.Errorf("MEDIA_SIGNING_SECRET must be at least 32 characters"))
		}
		fmt.Printf("%s/media/%s?%s\n",
			*base, *link, sign.Sign([]byte(secret), *link, sign.ExpiryFor(time.Now())))
		return
	}

	if *src == "" || *trackID == "" {
		fmt.Fprintln(os.Stderr, "usage: worker -in song.wav -track <uuid> [-store ./media]")
		os.Exit(2)
	}

	store, err := storage.NewFilesystem(*root)
	if err != nil {
		fail(err)
	}

	// Every transcode is bounded. ffmpeg on a hostile file can run for a very
	// long time, and a worker with no deadline is a worker that stops working.
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	info, err := transcode.Probe(ctx, *src)
	if err != nil {
		fail(err)
	}
	fmt.Printf("%s: %s, %d Hz, %d channels, %v\n",
		*src, info.Codec, info.SampleRate, info.Channels, info.Duration.Round(time.Millisecond))

	started := time.Now()
	renditions, err := transcode.Run(ctx, *src, *trackID, store)
	if err != nil {
		fail(err)
	}

	fmt.Printf("\n  %-8s %-9s %-10s %s\n", "quality", "segments", "size", "playlist")
	for _, r := range renditions {
		fmt.Printf("  %-8s %-9d %-10s %s\n",
			fmt.Sprintf("%dk", r.BitrateKbps), r.SegmentCount,
			fmt.Sprintf("%.1f KiB", float64(r.Bytes)/1024), r.PlaylistKey)
	}
	fmt.Printf("\ndone in %v\n", time.Since(started).Round(time.Millisecond))
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "worker: %v\n", err)
	os.Exit(1)
}
