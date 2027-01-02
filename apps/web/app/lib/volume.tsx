'use client';

import { useEffect, useState, type RefObject } from 'react';

import { Button } from '@earshot/ui';

const KEPT = 'earshot:volume';
type Volume = { level: number; muted: boolean };

function kept(): Volume {
  try {
    const { level, muted } = JSON.parse(localStorage.getItem(KEPT) ?? '') as Volume;
    if (level >= 0 && level <= 1) return { level, muted: muted === true };
  } catch {
    // Nothing kept, or a browser that keeps nothing.
  }
  return { level: 1, muted: false };
}

/**
 * How loud it is here. Whoever has the page read aloud cannot hear it over the
 * music, and turning the whole computer down turns both down. In a room there
 * is no pause to reach for either: that is the host's.
 */
export function VolumeControl({ of: audio }: { of: RefObject<HTMLAudioElement | null> }) {
  const [now, setNow] = useState<Volume | null>(null);
  const [adjustable, setAdjustable] = useState(true);

  useEffect(() => {
    setNow(kept());
    // On an iPhone it is always one, whatever it is set to.
    const probe = new Audio();
    probe.volume = 0.5;
    setAdjustable(probe.volume === 0.5);
  }, []);

  useEffect(() => {
    const el = audio.current;
    if (now === null || el === null) return;
    el.volume = now.level;
    el.muted = now.muted;
    try {
      localStorage.setItem(KEPT, JSON.stringify(now));
    } catch {
      // Then it is as loud as ever after a reload.
    }
  }, [now, audio]);

  const { level, muted } = now ?? { level: 1, muted: false };
  return (
    <div className="flex shrink-0 items-center gap-2">
      <Button
        size="sm"
        variant={muted ? 'on' : 'quiet'}
        aria-pressed={muted}
        onClick={() => setNow({ level, muted: !muted })}
      >
        Mute
      </Button>
      {adjustable && (
        <input
          type="range"
          aria-label="Volume"
          aria-valuetext={`${Math.round(level * 100)}%`}
          className="w-20 accent-accent"
          min={0}
          max={1}
          step={0.05}
          value={muted ? 0 : level}
          onChange={(e) => setNow({ level: Number(e.target.value), muted: false })}
        />
      )}
    </div>
  );
}
