// Live fleet/command change feed from /api/v1/events. Pages subscribe to be
// told when to refetch; the stream reconnects with backoff.

import { readEventStream, StreamError } from './sse';
import { auth, signOut } from './session.svelte';
import type { LiveEvent } from './types';

export type LiveState = 'connecting' | 'live' | 'reconnecting' | 'offline';

export const live = $state({ state: 'offline' as LiveState });

type Listener = (event: LiveEvent | { type: 'resync' }) => void;
const listeners = new Set<Listener>();

let controller: AbortController | null = null;

export function subscribe(listener: Listener): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

function emit(event: LiveEvent | { type: 'resync' }): void {
  for (const listener of listeners) {
    try {
      listener(event);
    } catch (err) {
      console.error('live listener failed', err);
    }
  }
}

export function startLive(): void {
  stopLive();
  const ctrl = new AbortController();
  controller = ctrl;
  void run(ctrl);
}

export function stopLive(): void {
  controller?.abort();
  controller = null;
  live.state = 'offline';
}

async function run(ctrl: AbortController): Promise<void> {
  let attempt = 0;
  let connectedBefore = false;
  while (!ctrl.signal.aborted && auth.token) {
    live.state = attempt === 0 && !connectedBefore ? 'connecting' : 'reconnecting';
    try {
      await readEventStream(
        '/api/v1/events',
        auth.token,
        (message) => {
          switch (message.event) {
            case 'ready':
              live.state = 'live';
              attempt = 0;
              // Anything may have changed while we were disconnected.
              if (connectedBefore) emit({ type: 'resync' });
              connectedBefore = true;
              break;
            case 'resync':
              emit({ type: 'resync' });
              break;
            case 'unauthorized':
              signOut('Your session expired. Please sign in again.');
              ctrl.abort();
              break;
            case 'agent':
            case 'command':
              try {
                emit(JSON.parse(message.data) as LiveEvent);
              } catch {
                /* ignore malformed event */
              }
              break;
          }
        },
        ctrl.signal,
      );
    } catch (err) {
      if (ctrl.signal.aborted) return;
      if (err instanceof StreamError && err.status === 401) {
        signOut('Your session is no longer valid. Please sign in again.');
        return;
      }
    }
    if (ctrl.signal.aborted) return;
    live.state = 'reconnecting';
    attempt++;
    const delay = Math.min(15000, 500 * 2 ** Math.min(attempt, 5)) * (0.8 + Math.random() * 0.4);
    await new Promise((resolve) => setTimeout(resolve, delay));
  }
}

/** Returns a debounced function (trailing edge). */
export function debounce(fn: () => void, wait = 250): () => void {
  let timer: ReturnType<typeof setTimeout> | null = null;
  return () => {
    if (timer) clearTimeout(timer);
    timer = setTimeout(() => {
      timer = null;
      fn();
    }, wait);
  };
}
