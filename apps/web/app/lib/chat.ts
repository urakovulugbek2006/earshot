/**
 * What this client knows of the room's chat, including what it has said and
 * not yet heard back.
 *
 * A message is given its id here, before it is sent, and stays "sending" until
 * the room says it back. That is what lets a dropped connection be survived
 * without asking the user anything: whatever is unconfirmed is sent again under
 * the same id, and the server answers a repeat with the original instead of
 * saying it twice.
 */
export type ChatMessage = {
  id: string;
  author: string;
  body: string;
  atMs: number;
  /** Taken back by its author or the host. The words are gone. */
  removed?: boolean | undefined;
};

export type ChatLine =
  | (ChatMessage & { status: 'sent' })
  | { id: string; body: string; status: 'sending' }
  | { id: string; body: string; status: 'failed'; reason: string };

/** A room left open all evening should not grow a list without end. */
const KEEP = 500;

export class ChatLog {
  private said: ChatMessage[] = [];
  private mine: Extract<ChatLine, { status: 'sending' | 'failed' }>[] = [];

  /** Everything there is to show: what the room heard, in its order, then what
   *  it has not. */
  get lines(): ChatLine[] {
    return [...this.said.map((m) => ({ ...m, status: 'sent' as const })), ...this.mine];
  }

  /** What has to be sent (again) on a new connection. Not what was refused:
   *  that was an answer. */
  get unconfirmed(): { id: string; body: string }[] {
    return this.mine.filter((m) => m.status === 'sending').map(({ id, body }) => ({ id, body }));
  }

  add(id: string, body: string): void {
    // Also how a refused message is tried again: same id, back in the queue.
    this.mine = [...this.mine.filter((m) => m.id !== id), { id, body, status: 'sending' }];
  }

  /** One line as it is said, or the last fifty on arrival. After a reconnect
   *  most of those are already here, and what was missed belongs between them.
   *  A line already here is touched only to take its words away: history read
   *  just before a removal can arrive just after it, and must not undo it. */
  heard(messages: ChatMessage[]): void {
    const known = new Set(this.said.map((m) => m.id));
    const fresh = messages.filter((m) => !known.has(m.id));
    const confirmed = new Set(messages.map((m) => m.id));
    this.mine = this.mine.filter((m) => !confirmed.has(m.id));
    const removed = new Map(messages.filter((m) => m.removed).map((m) => [m.id, m]));
    this.said = [...this.said.map((m) => removed.get(m.id) ?? m), ...fresh]
      .sort((a, b) => a.atMs - b.atMs)
      .slice(-KEEP);
  }

  refused(id: string, reason: string): boolean {
    const known = this.mine.some((m) => m.id === id);
    this.mine = this.mine.map((m) =>
      m.id === id ? { id, body: m.body, status: 'failed' as const, reason } : m
    );
    return known;
  }
}
