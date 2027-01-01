// Package transcode turns an uploaded file into HLS a browser can play.
//
// Everything here shells out to ffmpeg. That is the right call and not a
// compromise: audio decoding is the least safe code in any media system, and
// ffmpeg's is the implementation that has been attacked the most and fixed
// the most. Reimplementing it would be both worse and slower.
//
// It also gives one security property for free, and it is the reason the
// threat model says "re-encode everything": the uploaded bytes are never
// served. A polyglot file, a malformed container, a crafted header — none of
// them reach a listener, because what listeners get is output ffmpeg wrote.
package transcode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/urakovulugbek2006/earshot/pkg/storage"
)

// Ladder is the three qualities from ADR-0006.
var Ladder = []int{64, 128, 256}

// SegmentSeconds is four, decided by measurement in ADR-0016 after the
// original two turned out to be bought for a reason that did not exist.
const SegmentSeconds = 4

// Limits on what will be accepted. An upload endpoint without these is a
// way to fill a disk.
const (
	MinDuration = 1 * time.Second
	MaxDuration = 30 * time.Minute
)

// Refused is a file we do not want, said in words for whoever sent it. Any
// other error is ours to read: it can quote the file, or say where we keep
// things.
type Refused string

func (r Refused) Error() string { return string(r) }

// formats is what docs/08 says can be uploaded, by the names ffmpeg has for it.
//
// Left to guess, ffmpeg reads playlists too, and a playlist is a list of other
// files to open: ours, or anything the worker can reach over the network. What
// came back would be published as a track. Recent versions turn most of them away
// by themselves, and which version is installed is not what should decide it.
var formats = []string{"-format_whitelist", "mp3,flac,wav,mov", "-protocol_whitelist", "file"}

// Info is what the source file turned out to be.
type Info struct {
	Duration   time.Duration
	Codec      string
	SampleRate int
	Channels   int
}

// Rendition is one quality, stored and ready to play.
type Rendition struct {
	BitrateKbps    int
	SegmentSeconds int
	PlaylistKey    string
	DurationMs     int64
	SegmentCount   int
	Bytes          int64
}

type ffprobeOutput struct {
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
	Streams []struct {
		CodecType   string `json:"codec_type"`
		CodecName   string `json:"codec_name"`
		SampleRate  string `json:"sample_rate"`
		Channels    int    `json:"channels"`
		Disposition struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
	} `json:"streams"`
}

// Probe asks what the file is, and refuses it if the answer is wrong.
//
// This runs before any transcoding, because the cheapest way to survive a
// hostile upload is to spend as little as possible deciding to reject it.
func Probe(ctx context.Context, path string) (Info, error) {
	cmd := exec.CommandContext(ctx, "ffprobe",
		slices.Concat(formats, []string{"-v", "error",
			"-show_format", "-show_streams",
			"-of", "json", path})...)
	out, err := cmd.Output()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return Info{}, fmt.Errorf("ffprobe was stopped: %w", ctx.Err())
	case errors.As(err, &exit):
		return Info{}, Refused("That is not an MP3, FLAC, WAV or M4A file we can read")
	case err != nil:
		return Info{}, fmt.Errorf("ffprobe did not run: %w", err)
	}

	var probed ffprobeOutput
	if err := json.Unmarshal(out, &probed); err != nil {
		return Info{}, fmt.Errorf("ffprobe returned something unreadable: %w", err)
	}

	var info Info
	found := false
	for _, s := range probed.Streams {
		switch s.CodecType {
		case "audio":
			if found {
				continue // first audio stream wins; multi-track uploads are not in scope
			}
			found = true
			info.Codec = s.CodecName
			info.Channels = s.Channels
			info.SampleRate, _ = strconv.Atoi(s.SampleRate)
		case "video":
			// Cover art is a video stream with attached_pic set. Anything
			// else means this is a video file, and a music service that
			// quietly accepts video is a video service with extra steps.
			if s.Disposition.AttachedPic == 0 {
				return Info{}, Refused("That looks like video, not audio")
			}
		}
	}
	if !found {
		return Info{}, Refused("There is no audio in that file")
	}

	seconds, err := strconv.ParseFloat(strings.TrimSpace(probed.Format.Duration), 64)
	if err != nil {
		return Info{}, Refused("That file does not say how long it is")
	}
	info.Duration = time.Duration(seconds * float64(time.Second))

	switch {
	case info.Duration < MinDuration:
		return Info{}, Refused("That is shorter than a second")
	case info.Duration > MaxDuration:
		return Info{}, Refused(fmt.Sprintf("That is longer than %.0f minutes", MaxDuration.Minutes()))
	}
	return info, nil
}

// Run transcodes src into every rendition in the ladder and stores them.
//
// ffmpeg writes to a temporary directory and the files are then put through
// the Store, rather than ffmpeg writing to the destination. That is what
// keeps the storage port meaningful: ffmpeg cannot write to a bucket, and a
// pipeline that let it would only ever work on a disk.
func Run(ctx context.Context, src, trackID string, store storage.Store) ([]Rendition, error) {
	info, err := Probe(ctx, src)
	if err != nil {
		return nil, err
	}

	work, err := os.MkdirTemp("", "earshot-transcode-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)

	prefix := storage.TrackPrefix(trackID)
	out := make([]Rendition, 0, len(Ladder))

	for _, kbps := range Ladder {
		dir := filepath.Join(work, strconv.Itoa(kbps))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}

		cmd := exec.CommandContext(ctx, "ffmpeg", slices.Concat(formats, []string{
			"-nostdin", "-hide_banner", "-loglevel", "error",
			"-i", src,
			// Audio only. -vn drops cover art, which otherwise ends up as a
			// video stream inside every segment.
			"-vn",
			"-c:a", "aac", "-profile:a", "aac_low",
			"-b:a", strconv.Itoa(kbps) + "k",
			"-ar", "48000", "-ac", "2",
			"-f", "hls",
			"-hls_time", strconv.Itoa(SegmentSeconds),
			"-hls_playlist_type", "vod",
			"-hls_list_size", "0",
			"-hls_segment_filename", filepath.Join(dir, "s%04d.ts"),
			filepath.Join(dir, "index.m3u8"),
		})...)
		if stderr, err := cmd.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("ffmpeg failed at %dk: %w: %s", kbps, err, trim(stderr))
		}

		rendition, err := store_(ctx, store, dir, prefix, kbps, info)
		if err != nil {
			return nil, err
		}
		out = append(out, rendition)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].BitrateKbps < out[j].BitrateKbps })
	return out, nil
}

// store_ uploads one rendition's directory and describes what it wrote.
func store_(
	ctx context.Context, store storage.Store, dir, prefix string, kbps int, info Info,
) (Rendition, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Rendition{}, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	r := Rendition{
		BitrateKbps:    kbps,
		SegmentSeconds: SegmentSeconds,
		PlaylistKey:    fmt.Sprintf("%s/%d/index.m3u8", prefix, kbps),
		DurationMs:     info.Duration.Milliseconds(),
	}

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		key := fmt.Sprintf("%s/%d/%s", prefix, kbps, name)

		contentType := "video/mp2t"
		if strings.HasSuffix(name, ".m3u8") {
			contentType = "application/vnd.apple.mpegurl"
		} else {
			r.SegmentCount++
		}

		stat, err := e.Info()
		if err != nil {
			return Rendition{}, err
		}
		r.Bytes += stat.Size()

		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return Rendition{}, err
		}
		err = store.Put(ctx, key, contentType, f)
		f.Close()
		if err != nil {
			return Rendition{}, fmt.Errorf("storing %s: %w", key, err)
		}
	}

	if r.SegmentCount == 0 {
		return Rendition{}, fmt.Errorf("ffmpeg produced no segments at %dk", kbps)
	}
	return r, nil
}

func trim(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}
