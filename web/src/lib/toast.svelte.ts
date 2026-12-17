export type ToastKind = 'success' | 'error' | 'info';

export interface Toast {
  id: number;
  kind: ToastKind;
  message: string;
}

export const toasts = $state<Toast[]>([]);
let nextId = 1;

export function toast(message: string, kind: ToastKind = 'info', timeout = 4500): void {
  const id = nextId++;
  toasts.push({ id, kind, message });
  setTimeout(() => dismiss(id), timeout);
}

export function dismiss(id: number): void {
  const index = toasts.findIndex((t) => t.id === id);
  if (index >= 0) toasts.splice(index, 1);
}
