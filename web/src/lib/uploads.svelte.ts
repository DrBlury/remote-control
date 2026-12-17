import { ApiError, uploadFile, type UploadHandle } from './api';

export type UploadStatus = 'queued' | 'uploading' | 'done' | 'error' | 'conflict' | 'cancelled';

export interface UploadItem {
  id: number;
  agentId: string;
  name: string;
  /** Destination path on the agent. */
  target: string;
  /** Folder the upload lands in, used to refresh listings. */
  folder: string;
  size: number;
  sent: number;
  status: UploadStatus;
  error: string;
  overwrite: boolean;
  startedAt: number;
  finishedAt: number;
}

const CONCURRENCY = 3;

export const uploads = $state({ items: [] as UploadItem[], open: true });

// Kept outside the reactive state: File objects and XHR handles.
const files = new Map<number, File>();
const handles = new Map<number, UploadHandle>();
const listeners = new Set<(agentId: string, folder: string) => void>();
let nextId = 1;
let active = 0;

/** Called whenever an upload lands, to refresh the folder it landed in. */
export function onUploaded(listener: (agentId: string, folder: string) => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function enqueue(agentId: string, batch: { file: File; target: string; folder: string }[]): void {
  for (const { file, target, folder } of batch) {
    const id = nextId++;
    files.set(id, file);
    uploads.items.push({
      id,
      agentId,
      name: file.name,
      target,
      folder,
      size: file.size,
      sent: 0,
      status: 'queued',
      error: '',
      overwrite: false,
      startedAt: 0,
      finishedAt: 0,
    });
  }
  uploads.open = true;
  pump();
}

function find(id: number): UploadItem | undefined {
  return uploads.items.find((item) => item.id === id);
}

function pump(): void {
  while (active < CONCURRENCY) {
    const next = uploads.items.find((item) => item.status === 'queued');
    if (!next) return;
    start(next.id);
  }
}

function start(id: number): void {
  const item = find(id);
  const file = files.get(id);
  if (!item || !file) return;
  active++;
  item.status = 'uploading';
  item.sent = 0;
  item.error = '';
  item.startedAt = performance.now();
  const handle = uploadFile(item.agentId, item.target, file, {
    overwrite: item.overwrite,
    onProgress: (sent) => {
      const current = find(id);
      if (current) current.sent = sent;
    },
  });
  handles.set(id, handle);
  handle.promise
    .then(() => {
      const done = find(id);
      if (!done) return;
      done.status = 'done';
      done.sent = done.size;
      done.finishedAt = performance.now();
      files.delete(id);
      for (const listener of listeners) listener(done.agentId, done.folder);
    })
    .catch((err: unknown) => {
      const failed = find(id);
      if (!failed) return;
      const code = err instanceof ApiError ? err.code : 'error';
      failed.status = code === 'already_exists' ? 'conflict' : code === 'aborted' ? 'cancelled' : 'error';
      failed.error = err instanceof Error ? err.message : 'Upload failed';
    })
    .finally(() => {
      handles.delete(id);
      active--;
      pump();
    });
}

export function replace(id: number): void {
  const item = find(id);
  if (!item) return;
  item.overwrite = true;
  item.status = 'queued';
  pump();
}

export function retry(id: number): void {
  const item = find(id);
  if (!item || !files.has(id)) return;
  item.status = 'queued';
  pump();
}

export function cancel(id: number): void {
  const item = find(id);
  if (!item) return;
  if (item.status === 'uploading') handles.get(id)?.abort();
  else if (item.status === 'queued' || item.status === 'conflict') item.status = 'cancelled';
}

export function replaceAll(): void {
  for (const item of uploads.items) if (item.status === 'conflict') replace(item.id);
}

export function skipConflicts(): void {
  for (const item of uploads.items) if (item.status === 'conflict') item.status = 'cancelled';
}

export function cancelAll(): void {
  for (const item of uploads.items) cancel(item.id);
}

/** Removes finished, failed and cancelled uploads from the list. */
export function clearFinished(): void {
  uploads.items = uploads.items.filter((item) => {
    const keep = item.status === 'queued' || item.status === 'uploading' || item.status === 'conflict';
    if (!keep) files.delete(item.id);
    return keep;
  });
}
