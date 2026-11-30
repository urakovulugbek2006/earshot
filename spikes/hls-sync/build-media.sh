#!/usr/bin/env bash
# Regenerates everything run*.mjs needs. Idempotent.
set -euo pipefail
cd "$(dirname "$0")/media"

# 120 s: quiet 440 Hz bed, plus a 30 ms 4 kHz click at every whole second.
# The click is the ground truth -- reading currentTime back after a seek only
# returns your own assignment. ffmpeg's evaluator has no '<', hence lt().
ffmpeg -hide_banner -loglevel error -y \
  -f lavfi -i "aevalsrc=0.12*sin(2*PI*440*t)+0.55*sin(2*PI*4000*t)*lt(mod(t\,1)\,0.03):d=120:s=48000:c=mono" \
  -c:a pcm_s16le source.wav

for T in 2 6; do
  rm -rf "seg${T}s"; mkdir -p "seg${T}s"
  ffmpeg -hide_banner -loglevel error -y -i source.wav \
    -c:a aac -profile:a aac_low -b:a 128k -ar 48000 -ac 1 \
    -f hls -hls_time "$T" -hls_playlist_type vod -hls_list_size 0 \
    -hls_segment_filename "seg${T}s/s%04d.ts" "seg${T}s/index.m3u8"
  echo "seg${T}s: $(ls seg${T}s/*.ts | wc -l) segments, $(du -sk seg${T}s | cut -f1) KiB"
done

if [ ! -f hls.min.js ]; then
  tmp=$(mktemp -d)
  (cd "$tmp" && npm pack hls.js@1.5.17 >/dev/null 2>&1 && tar xzf hls.js-1.5.17.tgz)
  cp "$tmp/package/dist/hls.min.js" .
  rm -rf "$tmp"
  echo "hls.min.js: $(gzip -c hls.min.js | wc -c | awk '{printf "%.1f", $1/1024}') KiB gzip"
fi
