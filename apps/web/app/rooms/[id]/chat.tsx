'use client';

import { useEffect, useRef, useState, type FormEvent } from 'react';

import { Button, Field, Panel } from '@earshot/ui';

import type { ChatLine } from '../../lib/chat';

const clock = (ms: number) =>
  new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });

export function Chat({
  lines,
  called,
  say,
  mayRemove,
  unsay,
}: {
  lines: ChatLine[];
  /** What to call each author, by id. */
  called: ReadonlyMap<string, string>;
  say: (body: string, again?: string) => void;
  mayRemove: (author: string) => boolean;
  unsay: (id: string) => void;
}) {
  const [draft, setDraft] = useState('');
  const list = useRef<HTMLDivElement | null>(null);
  // Follow the conversation only while the reader is at the end of it: being
  // pulled down mid-sentence because somebody else spoke is worse than having
  // to scroll.
  const following = useRef(true);

  useEffect(() => {
    const el = list.current;
    if (el !== null && following.current) el.scrollTop = el.scrollHeight;
  }, [lines]);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const body = draft.trim();
    if (body === '') return;
    following.current = true;
    say(body);
    setDraft('');
  };

  return (
    <Panel title="Chat">
      <div
        ref={list}
        role="log"
        aria-label="Room chat"
        tabIndex={0}
        className="max-h-72 overflow-y-auto px-4 pt-4 text-[12px] focus-visible:outline-offset-[-2px]"
        onScroll={(e) => {
          const el = e.currentTarget;
          following.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
        }}
      >
        {lines.length === 0 && <p className="text-muted">Nobody has said anything yet.</p>}
        <ol>
        {lines.map((line) => (
          <li key={line.id} data-testid="chat-line" data-status={line.status} className="mb-2">
            {/* bdi: a right-to-left name must not reorder what follows it. */}
            <bdi data-testid="chat-author" className="mr-2 font-mono text-[11px] text-muted">
              {line.status === 'sent' ? called.get(line.author) : 'you'}
            </bdi>
            {line.status === 'sent' && line.removed ? (
              <span data-testid="chat-removed" className="text-muted italic">
                Message removed
              </span>
            ) : (
              <span data-testid="chat-body" className="break-words whitespace-pre-wrap">
                {line.body}
              </span>
            )}
            {line.status === 'sent' && (
              <time
                dateTime={new Date(line.atMs).toISOString()}
                className="ml-2 font-mono text-[11px] text-muted"
              >
                {clock(line.atMs)}
              </time>
            )}
            {line.status === 'sent' && !line.removed && mayRemove(line.author) && (
              <button
                type="button"
                className="ml-2 text-[11px] text-muted underline"
                aria-label={`Remove message: ${line.body.slice(0, 60)}`}
                onClick={() => unsay(line.id)}
              >
                Remove
              </button>
            )}
            {line.status === 'sending' && <span className="ml-2 text-[11px] text-muted">sending…</span>}
            {line.status === 'failed' && (
              <span className="ml-2 text-[11px] text-error">
                Not sent. {line.reason}{' '}
                <button type="button" className="underline" onClick={() => say(line.body, line.id)}>
                  Try again
                </button>
              </span>
            )}
          </li>
        ))}
        </ol>
      </div>
      <form onSubmit={submit} className="flex items-end gap-2 p-4">
        <Field
          id="chat-message"
          label="Message"
          className="min-w-0 flex-1"
          autoComplete="off"
          maxLength={2000}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
        />
        <Button type="submit">Send</Button>
      </form>
    </Panel>
  );
}
