import type { OperatorSession } from './types';

const STORAGE_KEY = 'rc.token';

function storedToken(): string {
  return sessionStorage.getItem(STORAGE_KEY) ?? localStorage.getItem(STORAGE_KEY) ?? '';
}

export const auth = $state({
  token: storedToken(),
  session: null as OperatorSession | null,
  // Set when the server rejected the stored token (shown on the login page).
  expiredMessage: '',
});

export function saveToken(token: string, remember: boolean): void {
  auth.token = token;
  sessionStorage.removeItem(STORAGE_KEY);
  localStorage.removeItem(STORAGE_KEY);
  (remember ? localStorage : sessionStorage).setItem(STORAGE_KEY, token);
}

export function signOut(message = ''): void {
  sessionStorage.removeItem(STORAGE_KEY);
  localStorage.removeItem(STORAGE_KEY);
  auth.token = '';
  auth.session = null;
  auth.expiredMessage = message;
}

export function can(permission: keyof OperatorSession['permissions']): boolean {
  return auth.session?.permissions[permission] ?? false;
}
