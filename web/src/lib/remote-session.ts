import { api } from './api';

export type SessionKind = 'terminal' | 'desktop';

export interface SessionEndInfo {
  reason: string;
  error?: string;
  exitCode?: number;
  /** WebSocket close code, when the socket closed without an end message. */
  code?: number;
}

export interface SessionHandlers {
  onReady?: () => void;
  onData?: (data: Uint8Array<ArrayBuffer>) => void;
  onControl?: (message: Record<string, unknown>) => void;
  onEnd?: (info: SessionEndInfo) => void;
}

export interface RemoteSession {
  sendData: (data: Uint8Array | string) => void;
  sendControl: (message: Record<string, unknown>) => void;
  /** Bytes queued in the browser but not yet sent. */
  buffered: () => number;
  close: () => void;
}

const closeMessages: Record<number, string> = {
  1006: 'The connection to the control plane was lost.',
  4400: 'The session request was malformed.',
  4401: 'The session ticket was rejected or expired. Start a new session.',
  4409: 'The agent is not connected.',
  4429: 'Too many sessions are open on this agent.',
  4502: 'The agent could not open the session.',
  4504: 'The agent did not respond in time.',
};

const encoder = new TextEncoder();

/**
 * Opens a terminal or desktop session. The ticket from the authenticated
 * POST is sent as the first message, so no credential appears in the URL.
 */
export async function openSession(
  agentId: string,
  kind: SessionKind,
  params: Record<string, unknown>,
  handlers: SessionHandlers,
): Promise<RemoteSession> {
  const { session_id, ticket } = await api.createSession(agentId, kind, params);
  const scheme = location.protocol === 'https:' ? 'wss' : 'ws';
  const socket = new WebSocket(`${scheme}://${location.host}/api/v1/sessions/${encodeURIComponent(session_id)}/socket`);
  socket.binaryType = 'arraybuffer';
  let ended = false;

  const end = (info: SessionEndInfo) => {
    if (ended) return;
    ended = true;
    handlers.onEnd?.(info);
  };

  socket.onopen = () => socket.send(JSON.stringify({ ticket }));
  socket.onmessage = (event) => {
    if (typeof event.data !== 'string') {
      handlers.onData?.(new Uint8Array(event.data as ArrayBuffer));
      return;
    }
    let message: Record<string, unknown>;
    try {
      message = JSON.parse(event.data);
    } catch {
      return;
    }
    if (message.type === 'ready') handlers.onReady?.();
    else if (message.type === 'end') {
      end({
        reason: String(message.reason ?? 'ended'),
        error: message.error ? String(message.error) : undefined,
        exitCode: typeof message.exit_code === 'number' ? message.exit_code : undefined,
      });
    } else handlers.onControl?.(message);
  };
  socket.onclose = (event) => {
    end({
      reason: event.code === 1000 ? 'closed' : 'disconnected',
      error: event.code === 1000 ? undefined : event.reason || closeMessages[event.code] || `Connection closed (${event.code}).`,
      code: event.code,
    });
  };

  return {
    sendData: (data) => {
      if (socket.readyState === WebSocket.OPEN) socket.send(typeof data === 'string' ? encoder.encode(data) : data);
    },
    sendControl: (message) => {
      if (socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify(message));
    },
    buffered: () => socket.bufferedAmount,
    close: () => {
      ended = true;
      socket.close(1000, 'closed by operator');
    },
  };
}
