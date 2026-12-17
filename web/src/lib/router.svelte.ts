// Minimal hash router: #/path?query

export const route = $state({
  path: '/',
  query: new URLSearchParams(),
});

function parse(): void {
  const hash = window.location.hash.replace(/^#/, '') || '/';
  const [path, search] = hash.split('?', 2);
  route.path = path.startsWith('/') ? path : `/${path}`;
  route.query = new URLSearchParams(search ?? '');
}

window.addEventListener('hashchange', parse);
parse();

export function navigate(to: string): void {
  const target = to.startsWith('#') ? to : `#${to}`;
  if (window.location.hash === target) {
    parse();
  } else {
    window.location.hash = target;
  }
}

/** Matches "/commands/:id" style patterns, returning params or null. */
export function match(pattern: string, path: string): Record<string, string> | null {
  const p = pattern.split('/').filter(Boolean);
  const s = path.split('/').filter(Boolean);
  if (p.length !== s.length) return null;
  const params: Record<string, string> = {};
  for (let i = 0; i < p.length; i++) {
    if (p[i].startsWith(':')) {
      params[p[i].slice(1)] = decodeURIComponent(s[i]);
    } else if (p[i] !== s[i]) {
      return null;
    }
  }
  return params;
}
