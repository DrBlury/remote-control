import { auth, signOut } from './session.svelte';
import type {
  Agent,
  AgentDetail,
  AuditEvent,
  Command,
  CreateCommandInput,
  OperatorSession,
  OutputChunk,
  Overview,
  Page,
  CommandTarget,
  FileListing,
  SessionTicket,
} from './types';

export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
    readonly code: string,
  ) {
    super(message);
  }
}

async function request<T>(method: string, path: string, body?: unknown, token = auth.token): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' };
  if (token) headers.Authorization = `Bearer ${token}`;
  if (body !== undefined) headers['Content-Type'] = 'application/json';

  let response: Response;
  try {
    response = await fetch(`/api/v1${path}`, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      cache: 'no-store',
    });
  } catch {
    throw new ApiError(`Cannot reach the control plane at ${location.host}. Check that it is running.`, 0, 'network');
  }

  let payload: any = null;
  const text = await response.text();
  if (text) {
    try {
      payload = JSON.parse(text);
    } catch {
      payload = null;
    }
  }
  if (!response.ok) {
    const message = payload?.error?.message ?? `Request failed (HTTP ${response.status})`;
    const code = payload?.error?.code ?? 'error';
    if (response.status === 401 && token && token === auth.token) {
      signOut('Your session is no longer valid. Please sign in again.');
    }
    throw new ApiError(message, response.status, code);
  }
  return payload as T;
}

function qs(params: Record<string, string | number | undefined>): string {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined && value !== '') search.set(key, String(value));
  }
  const s = search.toString();
  return s ? `?${s}` : '';
}

export const api = {
  session: (token?: string) => request<OperatorSession>('GET', '/session', undefined, token),
  overview: () => request<Overview>('GET', '/overview'),
  agents: async () => (await request<{ agents: Agent[] }>('GET', '/agents?page_size=1000')).agents,
  agent: (id: string) => request<AgentDetail>('GET', `/agents/${encodeURIComponent(id)}`),
  resetAgentIdentity: (id: string) => request<{ reset: boolean }>('POST', `/agents/${encodeURIComponent(id)}/reset-identity`),
  commands: async (params: { page?: number; page_size?: number; status?: string; agent_id?: string }): Promise<Page<Command>> => {
    const res = await request<{ commands: Command[]; total: number; page: number; page_size: number }>(
      'GET',
      `/commands${qs(params)}`,
    );
    return { items: res.commands, total: res.total, page: res.page, page_size: res.page_size };
  },
  command: async (id: string) => (await request<{ command: Command }>('GET', `/commands/${encodeURIComponent(id)}`)).command,
  createCommand: (input: CreateCommandInput) =>
    request<{ command: Command; deduplicated: boolean }>('POST', '/commands', input),
  cancelCommand: (id: string, reason: string) =>
    request<{ cancelled: boolean; command: Command }>('POST', `/commands/${encodeURIComponent(id)}/cancel`, { reason }),
  output: (targetId: string, fromSeq = 0, limit = 5000) =>
    request<{ chunks: OutputChunk[]; target: CommandTarget; more: boolean }>(
      'GET',
      `/targets/${encodeURIComponent(targetId)}/output${qs({ from_seq: fromSeq, limit })}`,
    ),
  createSession: (agentId: string, kind: 'terminal' | 'desktop', params: Record<string, unknown> = {}) =>
    request<SessionTicket>('POST', `/agents/${encodeURIComponent(agentId)}/sessions`, { kind, params }),
  listFiles: (agentId: string, path: string) =>
    request<FileListing>('GET', `/agents/${encodeURIComponent(agentId)}/files${qs({ path })}`),
  fileOp: <T = Record<string, unknown>>(agentId: string, op: string, params: Record<string, unknown>) =>
    request<T>('POST', `/agents/${encodeURIComponent(agentId)}/files/ops`, { op, ...params }),
  createDownload: (agentId: string, paths: string[]) =>
    request<{ url: string; expires_at: string }>('POST', `/agents/${encodeURIComponent(agentId)}/files/downloads`, { paths }),
  audit: async (page: number, pageSize: number): Promise<Page<AuditEvent>> => {
    const res = await request<{ events: AuditEvent[]; total: number; page: number; page_size: number }>(
      'GET',
      `/audit${qs({ page, page_size: pageSize })}`,
    );
    return { items: res.events, total: res.total, page: res.page, page_size: res.page_size };
  },
};

export interface UploadHandle {
  promise: Promise<{ path: string; size: number }>;
  abort: () => void;
}

/**
 * Streams a file to the agent. XHR rather than fetch, because only XHR
 * reports upload progress.
 */
export function uploadFile(
  agentId: string,
  path: string,
  body: Blob,
  options: { overwrite?: boolean; onProgress?: (sent: number, total: number) => void } = {},
): UploadHandle {
  const xhr = new XMLHttpRequest();
  const promise = new Promise<{ path: string; size: number }>((resolve, reject) => {
    const query = qs({ path, overwrite: options.overwrite ? 'true' : undefined });
    xhr.open('PUT', `/api/v1/agents/${encodeURIComponent(agentId)}/files/content${query}`);
    xhr.setRequestHeader('Authorization', `Bearer ${auth.token}`);
    xhr.setRequestHeader('Content-Type', 'application/octet-stream');
    xhr.upload.onprogress = (event) => options.onProgress?.(event.loaded, event.lengthComputable ? event.total : body.size);
    xhr.onload = () => {
      let payload: any = null;
      try {
        payload = JSON.parse(xhr.responseText);
      } catch {
        payload = null;
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        resolve({ path: payload?.path ?? path, size: payload?.size ?? body.size });
        return;
      }
      if (xhr.status === 401) signOut('Your session is no longer valid. Please sign in again.');
      reject(
        new ApiError(
          payload?.error?.message ?? `Upload failed (HTTP ${xhr.status})`,
          xhr.status,
          payload?.error?.code ?? 'error',
        ),
      );
    };
    xhr.onerror = () => reject(new ApiError('The upload was interrupted. Check your connection.', 0, 'network'));
    xhr.onabort = () => reject(new ApiError('Upload cancelled', 0, 'aborted'));
    xhr.send(body);
  });
  return { promise, abort: () => xhr.abort() };
}

/** Starts a browser download through a single-use link. */
export async function downloadPaths(agentId: string, paths: string[]): Promise<void> {
  const { url } = await api.createDownload(agentId, paths);
  const link = document.createElement('a');
  link.href = url;
  link.rel = 'noopener';
  link.download = '';
  document.body.appendChild(link);
  link.click();
  link.remove();
}
