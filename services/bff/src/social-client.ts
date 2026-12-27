/**
 * How the BFF reaches social-svc.
 *
 * Rooms only, for now. Note what the BFF does *not* do here: it never
 * touches the sync socket. The browser opens that directly, carrying a
 * ticket social-svc minted — ADR-0022 says why, and what it would take to
 * change the decision.
 */
import type { Answer } from './identity-client.ts';

export type Room = {
  id: string;
  name: string;
  hostId: string;
  queuePermission: 'host_only' | 'open';
  createdAt: string;
  closed: boolean;
  /** Only ever present for the host. It is the whole access control. */
  inviteCode?: string;
};

export type RoomTicket = {
  room: Room;
  socketUrl: string;
  socketToken: string;
  expiresAt: string;
};

export interface SocialClient {
  createRoom(input: {
    userId: string;
    name: string;
    queuePermission?: 'host_only' | 'open';
  }): Promise<Answer<Room>>;
  room(input: { userId: string; roomId: string }): Promise<Answer<Room>>;
  closeRoom(input: { userId: string; roomId: string }): Promise<Answer<null>>;
  rotateInviteCode(input: { userId: string; roomId: string }): Promise<Answer<Room>>;
  removedPeople(input: { userId: string; roomId: string }): Promise<Answer<{ userIds: string[] }>>;
  removePerson(input: { userId: string; roomId: string; personId: string }): Promise<Answer<null>>;
  readmitPerson(input: { userId: string; roomId: string; personId: string }): Promise<Answer<null>>;
  join(input: { userId: string; inviteCode?: string; roomId?: string }): Promise<Answer<RoomTicket>>;
}

export function httpSocialClient(baseUrl: string, timeoutMs = 2000): SocialClient {
  const call = async <T>(
    path: string,
    userId: string,
    init?: { method?: string; body?: unknown }
  ): Promise<Answer<T>> => {
    const res = await fetch(new URL(path, baseUrl), {
      method: init?.method ?? 'GET',
      headers: {
        'content-type': 'application/json',
        // The identity, forwarded. Not a permission: social-svc decides
        // what this person may do with this room.
        'x-earshot-user': userId,
      },
      ...(init?.body === undefined ? {} : { body: JSON.stringify(init.body) }),
      signal: AbortSignal.timeout(timeoutMs),
    });
    if (res.status === 204) return { ok: true, status: 204, body: null as T };
    const body = await res.json().catch(() => null);
    return res.ok
      ? { ok: true, status: res.status, body: body as T }
      : { ok: false, status: res.status, problem: body };
  };

  const removed = (roomId: string, personId?: string) =>
    `/rooms/${encodeURIComponent(roomId)}/removed` +
    (personId === undefined ? '' : `/${encodeURIComponent(personId)}`);

  return {
    createRoom: ({ userId, name, queuePermission }) =>
      call<Room>('/rooms', userId, {
        method: 'POST',
        body: { name, ...(queuePermission === undefined ? {} : { queuePermission }) },
      }),
    room: ({ userId, roomId }) => call<Room>(`/rooms/${encodeURIComponent(roomId)}`, userId),
    closeRoom: ({ userId, roomId }) =>
      call<null>(`/rooms/${encodeURIComponent(roomId)}`, userId, { method: 'DELETE' }),
    rotateInviteCode: ({ userId, roomId }) =>
      call<Room>(`/rooms/${encodeURIComponent(roomId)}/invite-code`, userId, { method: 'POST' }),
    removedPeople: ({ userId, roomId }) => call(removed(roomId), userId),
    removePerson: ({ userId, roomId, personId }) =>
      call(removed(roomId, personId), userId, { method: 'PUT' }),
    readmitPerson: ({ userId, roomId, personId }) =>
      call(removed(roomId, personId), userId, { method: 'DELETE' }),
    join: ({ userId, inviteCode, roomId }) =>
      call<RoomTicket>('/rooms/join', userId, {
        method: 'POST',
        body: {
          ...(inviteCode === undefined ? {} : { inviteCode }),
          ...(roomId === undefined ? {} : { roomId }),
        },
      }),
  };
}
