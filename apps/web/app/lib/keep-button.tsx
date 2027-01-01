'use client';

import { useRef, useState } from 'react';

import { Button } from '@earshot/ui';

import { useSession } from './session';

/** Like, or follow: something is kept until the button is pressed again. */
export function KeepButton({
  path,
  name,
  words: [off, on],
  kept: initially,
  onKept,
}: {
  /** PUT to keep, DELETE to let go. */
  path: string;
  name: string;
  words: [off: string, on: string];
  kept: boolean;
  onKept?: ((kept: boolean) => void) | undefined;
}) {
  const { authedFetch } = useSession();
  const [kept, setKept] = useState(initially);
  // A second press waits its turn by being ignored. Sent at once, the two could
  // arrive in either order and leave the opposite of what is on the screen.
  const busy = useRef(false);

  async function toggle() {
    if (busy.current) return;
    busy.current = true;
    setKept(!kept);
    const res = await authedFetch(path, { method: kept ? 'DELETE' : 'PUT' }).catch(() => null);
    if (res?.ok) onKept?.(!kept);
    else setKept(kept);
    busy.current = false;
  }

  return (
    <Button
      variant={kept ? 'ghost' : 'quiet'}
      size="sm"
      // The name stays and the state is said by aria-pressed. Changing both
      // reads as "Unlike, pressed", which is neither.
      aria-label={`${off} ${name}`}
      aria-pressed={kept}
      onClick={() => void toggle()}
    >
      {kept ? on : off}
    </Button>
  );
}
