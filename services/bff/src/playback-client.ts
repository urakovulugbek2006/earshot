/** How the BFF reaches playback-svc: the queue, where somebody is in it, and what they played. */
import type { Answer } from './identity-client.ts';
import { caller } from './social-client.ts';

export type QueueEntry = {
  id: string;
  sortKey: string;
  trackId: string;
  addedBy: string;
  addedAt: string;
};
export type Queue = {
  id: string;
  shuffled: boolean;
  repeat: 'off' | 'all' | 'one';
  items: QueueEntry[];
};
export type PlaybackState = {
  item: QueueEntry | null;
  positionMs: number;
  isPlaying: boolean;
  deviceId: string | null;
  updatedAt: string;
};

export interface PlaybackClient {
  queue(userId: string): Promise<Answer<Queue>>;
  replaceQueue(userId: string, body: object): Promise<Answer<Queue>>;
  setMode(userId: string, body: object): Promise<Answer<Queue>>;
  clearQueue(userId: string): Promise<Answer<null>>;
  addItem(userId: string, body: object): Promise<Answer<QueueEntry>>;
  moveItem(userId: string, itemId: string, to: object): Promise<Answer<QueueEntry>>;
  removeItem(userId: string, itemId: string): Promise<Answer<null>>;
  state(userId: string): Promise<Answer<PlaybackState>>;
  report(userId: string, body: object): Promise<Answer<null>>;
  recent(userId: string, limit?: number): Promise<Answer<{ trackIds: string[] }>>;
}

export function httpPlaybackClient(baseUrl: string, timeoutMs = 2000): PlaybackClient {
  const call = caller(baseUrl, timeoutMs);
  const at = (itemId: string) => `/queue/items/${encodeURIComponent(itemId)}`;
  return {
    queue: (userId) => call('/queue', userId),
    replaceQueue: (userId, body) => call('/queue', userId, { method: 'PUT', body }),
    setMode: (userId, body) => call('/queue', userId, { method: 'PATCH', body }),
    clearQueue: (userId) => call('/queue', userId, { method: 'DELETE' }),
    addItem: (userId, body) => call('/queue/items', userId, { method: 'POST', body }),
    moveItem: (userId, itemId, body) => call(at(itemId), userId, { method: 'PATCH', body }),
    removeItem: (userId, itemId) => call(at(itemId), userId, { method: 'DELETE' }),
    state: (userId) => call('/state', userId),
    report: (userId, body) => call('/state', userId, { method: 'PUT', body }),
    recent: (userId, limit) =>
      call(`/recently-played${limit === undefined ? '' : `?limit=${limit}`}`, userId),
  };
}
