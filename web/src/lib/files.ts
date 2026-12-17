import type { FileEntry } from './types';

/** Directories, including links that point at one. */
export function isDir(entry: Pick<FileEntry, 'kind' | 'target_kind'>): boolean {
  return entry.kind === 'dir' || (entry.kind === 'symlink' && entry.target_kind === 'dir');
}

export function joinPath(dir: string, name: string, separator: string): string {
  return dir.endsWith(separator) ? dir + name : dir + separator + name;
}

export function baseName(path: string, separator: string): string {
  const trimmed = path.length > 1 && path.endsWith(separator) ? path.slice(0, -1) : path;
  const i = trimmed.lastIndexOf(separator);
  return i >= 0 ? trimmed.slice(i + 1) || trimmed : trimmed;
}

export interface Crumb {
  name: string;
  path: string;
}

/** Splits an absolute path into clickable segments, root first. */
export function breadcrumbs(path: string, separator: string): Crumb[] {
  if (separator === '/') {
    const parts = path.split('/').filter(Boolean);
    return [{ name: '/', path: '/' }, ...parts.map((name, i) => ({ name, path: '/' + parts.slice(0, i + 1).join('/') }))];
  }
  // Windows: "C:\Users\me" or "\\server\share\dir".
  const parts = path.split('\\').filter(Boolean);
  if (parts.length === 0) return [{ name: path, path }];
  const root = path.startsWith('\\\\') ? `\\\\${parts[0]}\\${parts[1] ?? ''}\\` : `${parts[0]}\\`;
  const rest = path.startsWith('\\\\') ? parts.slice(2) : parts.slice(1);
  return [
    { name: root.replace(/\\$/, ''), path: root },
    ...rest.map((name, i) => ({ name, path: root + rest.slice(0, i + 1).join('\\') })),
  ];
}

const iconByExtension: Record<string, string> = {};
for (const ext of 'png jpg jpeg gif webp svg bmp ico heic tif tiff avif'.split(' ')) iconByExtension[ext] = 'image';
for (const ext of 'zip gz tgz tar bz2 xz 7z rar zst deb rpm dmg iso jar'.split(' ')) iconByExtension[ext] = 'archive';
for (const ext of 'js mjs cjs ts tsx jsx go rs py rb java kt c h cc cpp hpp cs php swift sh bash zsh ps1 json yaml yml toml xml html css scss svelte vue sql proto lua'.split(' ')) {
  iconByExtension[ext] = 'fileCode';
}
for (const ext of 'txt md log csv tsv conf ini env cfg rst pem crt key service'.split(' ')) iconByExtension[ext] = 'fileText';

export function iconFor(entry: FileEntry): string {
  if (isDir(entry)) return 'folder';
  if (entry.kind === 'symlink') return 'symlink';
  const dot = entry.name.lastIndexOf('.');
  const ext = dot > 0 ? entry.name.slice(dot + 1).toLowerCase() : '';
  return iconByExtension[ext] ?? 'file';
}

export type SortKey = 'name' | 'size' | 'modified' | 'kind';

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });

/** Folders first, then by the chosen column. */
export function sortEntries(entries: FileEntry[], key: SortKey, ascending: boolean): FileEntry[] {
  const dir = ascending ? 1 : -1;
  const extension = (name: string) => {
    const dot = name.lastIndexOf('.');
    return dot > 0 ? name.slice(dot + 1).toLowerCase() : '';
  };
  return [...entries].sort((a, b) => {
    const folders = Number(isDir(b)) - Number(isDir(a));
    if (folders !== 0) return folders;
    let order = 0;
    if (key === 'size') order = a.size - b.size;
    else if (key === 'modified') order = (a.modified ?? '').localeCompare(b.modified ?? '');
    else if (key === 'kind') order = collator.compare(extension(a.name), extension(b.name));
    return (order || collator.compare(a.name, b.name)) * dir;
  });
}

export interface DroppedFile {
  file: File;
  /** Path relative to the drop target, using "/" separators. */
  relative: string;
}

export interface DroppedTree {
  files: DroppedFile[];
  /** Folders to create, parents before children. */
  folders: string[];
}

/**
 * Reads files and folders dropped from the operating system. Must be called
 * synchronously inside the drop handler: the item list is cleared afterwards.
 */
export function readDrop(transfer: DataTransfer): Promise<DroppedTree> {
  const entries = Array.from(transfer.items)
    .filter((item) => item.kind === 'file')
    .map((item) => item.webkitGetAsEntry?.() ?? null);
  const plainFiles = Array.from(transfer.files);

  return (async () => {
    const tree: DroppedTree = { files: [], folders: [] };
    if (entries.length === 0 || entries.some((e) => e === null)) {
      tree.files = plainFiles.map((file) => ({ file, relative: file.name }));
      return tree;
    }
    const walk = async (entry: FileSystemEntry, prefix: string): Promise<void> => {
      if (entry.isFile) {
        const file = await new Promise<File>((resolve, reject) => (entry as FileSystemFileEntry).file(resolve, reject));
        tree.files.push({ file, relative: prefix + entry.name });
        return;
      }
      if (!entry.isDirectory) return;
      const folder = prefix + entry.name;
      tree.folders.push(folder);
      const reader = (entry as FileSystemDirectoryEntry).createReader();
      // readEntries returns results in batches until it returns none.
      for (;;) {
        const batch = await new Promise<FileSystemEntry[]>((resolve, reject) => reader.readEntries(resolve, reject));
        if (batch.length === 0) break;
        for (const child of batch) await walk(child, `${folder}/`);
      }
    };
    for (const entry of entries) await walk(entry!, '');
    return tree;
  })();
}

/** Turns a "/" relative path into one for the agent's platform. */
export function nativeRelative(relative: string, separator: string): string {
  return separator === '/' ? relative : relative.split('/').join(separator);
}
