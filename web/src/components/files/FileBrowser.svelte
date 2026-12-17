<script lang="ts">
  import { tick, untrack } from 'svelte';
  import { MediaQuery, SvelteSet } from 'svelte/reactivity';
  import { api, ApiError, downloadPaths } from '../../lib/api';
  import { navigate, route } from '../../lib/router.svelte';
  import { toast } from '../../lib/toast.svelte';
  import { bytes, dateTime, relativeTime } from '../../lib/format';
  import { clock } from '../../lib/now.svelte';
  import {
    baseName,
    breadcrumbs,
    iconFor,
    isDir,
    joinPath,
    nativeRelative,
    readDrop,
    sortEntries,
    type DroppedTree,
    type SortKey,
  } from '../../lib/files';
  import { enqueue, onUploaded } from '../../lib/uploads.svelte';
  import type { FileEntry, FileListing } from '../../lib/types';
  import Icon from '../Icon.svelte';
  import Modal from '../Modal.svelte';
  import UploadQueue from './UploadQueue.svelte';

  let { agentId }: { agentId: string } = $props();

  const compact = new MediaQuery('(max-width: 900px)');
  const rowHeight = $derived(compact.current ? 48 : 34);
  const OVERSCAN = 12;
  const INTERNAL = 'application/x-rc-paths';
  const HIDDEN_KEY = 'rc.files.showHidden';

  // ---- loading ----

  const requestedPath = $derived(route.query.get('path') ?? '');
  let listing = $state<FileListing | null>(null);
  let loading = $state(true);
  let error = $state('');
  let loadSeq = 0;

  async function load(path: string) {
    const seq = ++loadSeq;
    loading = true;
    try {
      const result = await api.listFiles(agentId, path);
      if (seq !== loadSeq) return;
      const changedFolder = result.path !== listing?.path;
      listing = result;
      error = '';
      if (changedFolder) {
        selected.clear();
        anchor = -1;
        focusIndex = -1;
        filter = '';
        viewport?.scrollTo({ top: 0 });
      } else {
        const existing = new Set(result.entries.map((e) => e.path));
        for (const path of [...selected]) if (!existing.has(path)) selected.delete(path);
      }
    } catch (err) {
      if (seq !== loadSeq) return;
      error = err instanceof Error ? err.message : 'Could not list this folder';
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  const reload = () => load(listing?.path ?? requestedPath);

  $effect(() => {
    const path = requestedPath;
    untrack(() => load(path));
  });

  // Refresh when an upload lands in the folder being shown.
  $effect(() => {
    let timer = 0;
    const stop = onUploaded((agent, folder) => {
      if (agent !== agentId || folder !== listing?.path) return;
      clearTimeout(timer);
      timer = window.setTimeout(reload, 250);
    });
    return () => {
      clearTimeout(timer);
      stop();
    };
  });

  function go(path: string) {
    menu = null;
    navigate(`/agents/${encodeURIComponent(agentId)}/files?path=${encodeURIComponent(path)}`);
  }

  function goUp() {
    if (listing?.parent) go(listing.parent);
  }

  // ---- view ----

  let showHidden = $state(localStorage.getItem(HIDDEN_KEY) === '1');
  let filter = $state('');
  let sortKey = $state<SortKey>('name');
  let ascending = $state(true);

  const separator = $derived(listing?.separator ?? '/');
  const crumbs = $derived(listing ? breadcrumbs(listing.path, separator) : []);
  const visible = $derived.by(() => {
    if (!listing) return [];
    const query = filter.trim().toLowerCase();
    const entries = listing.entries.filter(
      (entry) => (showHidden || !entry.hidden) && (!query || entry.name.toLowerCase().includes(query)),
    );
    return sortEntries(entries, sortKey, ascending);
  });
  const hiddenCount = $derived(listing ? listing.entries.filter((e) => e.hidden).length : 0);

  function toggleHidden() {
    showHidden = !showHidden;
    localStorage.setItem(HIDDEN_KEY, showHidden ? '1' : '0');
  }

  function sortBy(key: SortKey) {
    if (sortKey === key) ascending = !ascending;
    else {
      sortKey = key;
      ascending = key === 'name' || key === 'kind';
    }
  }

  // ---- virtual list ----

  let viewport: HTMLDivElement | undefined = $state();
  let scrollTop = $state(0);
  let viewportHeight = $state(500);
  const first = $derived(Math.max(0, Math.floor(scrollTop / rowHeight) - OVERSCAN));
  const last = $derived(Math.min(visible.length, Math.ceil((scrollTop + viewportHeight) / rowHeight) + OVERSCAN));
  const windowed = $derived(visible.slice(first, last).map((entry, i) => ({ entry, index: first + i })));

  function ensureVisible(index: number) {
    if (!viewport) return;
    const top = index * rowHeight;
    if (top < viewport.scrollTop) viewport.scrollTop = top;
    else if (top + rowHeight > viewport.scrollTop + viewport.clientHeight) viewport.scrollTop = top + rowHeight - viewport.clientHeight;
  }

  // ---- selection ----

  const selected = new SvelteSet<string>();
  let anchor = -1;
  let focusIndex = $state(-1);
  const selectedEntries = $derived(visible.filter((entry) => selected.has(entry.path)));
  const selectedSize = $derived(selectedEntries.reduce((sum, e) => sum + (isDir(e) ? 0 : e.size), 0));

  function selectOnly(index: number) {
    selected.clear();
    if (visible[index]) selected.add(visible[index].path);
    anchor = index;
    focusIndex = index;
  }

  function toggleAt(index: number) {
    const path = visible[index]?.path;
    if (!path) return;
    if (selected.has(path)) selected.delete(path);
    else selected.add(path);
    anchor = index;
    focusIndex = index;
  }

  function selectRange(from: number, to: number, additive: boolean) {
    if (!additive) selected.clear();
    const [lo, hi] = from < to ? [from, to] : [to, from];
    for (let i = lo; i <= hi; i++) if (visible[i]) selected.add(visible[i].path);
    focusIndex = to;
  }

  function selectAll() {
    for (const entry of visible) selected.add(entry.path);
  }

  let suppressClick = false;

  function clickRow(event: MouseEvent, index: number) {
    if (suppressClick) return;
    event.stopPropagation();
    if (event.shiftKey && anchor >= 0) selectRange(anchor, index, event.metaKey || event.ctrlKey);
    else if (event.metaKey || event.ctrlKey) toggleAt(index);
    else selectOnly(index);
  }

  function clickBackground(event: MouseEvent) {
    if (suppressClick || (event.target as HTMLElement).closest('.row, button, input')) return;
    if (!event.metaKey && !event.ctrlKey && !event.shiftKey) selected.clear();
  }

  // ---- area (marquee) selection ----

  let marquee = $state<{ x0: number; y0: number; x1: number; y1: number } | null>(null);

  function contentPoint(event: { clientX: number; clientY: number }) {
    const rect = viewport!.getBoundingClientRect();
    return { x: event.clientX - rect.left, y: event.clientY - rect.top + viewport!.scrollTop };
  }

  function startMarquee(event: PointerEvent) {
    if (event.pointerType === 'touch' || event.button !== 0 || !viewport || renaming) return;
    const target = event.target as HTMLElement;
    if (target.closest('[draggable="true"], input, button, a')) return;
    const origin = contentPoint(event);
    const base = event.metaKey || event.ctrlKey || event.shiftKey ? new Set(selected) : new Set<string>();
    let latest: PointerEvent = event;
    let moved = false;
    let frame = 0;

    const update = () => {
      const point = contentPoint(latest);
      if (!moved && Math.hypot(point.x - origin.x, point.y - origin.y) < 5) return;
      moved = true;
      const height = visible.length * rowHeight;
      const y = Math.max(0, Math.min(point.y, Math.max(height, viewport!.clientHeight)));
      marquee = { x0: origin.x, y0: origin.y, x1: Math.max(0, point.x), y1: y };
      const top = Math.min(origin.y, y);
      const bottom = Math.max(origin.y, y);
      const from = Math.floor(top / rowHeight);
      const to = Math.min(visible.length - 1, Math.floor(bottom / rowHeight));
      selected.clear();
      for (const path of base) selected.add(path);
      for (let i = Math.max(0, from); i <= to; i++) selected.add(visible[i].path);
      if (to >= from && to >= 0) focusIndex = y > origin.y ? to : Math.max(0, from);
    };
    // Scroll while the pointer is held near the top or bottom edge.
    const autoScroll = () => {
      if (moved && viewport) {
        const rect = viewport.getBoundingClientRect();
        const edge = 32;
        let delta = 0;
        if (latest.clientY < rect.top + edge) delta = -Math.ceil((rect.top + edge - latest.clientY) / 2);
        else if (latest.clientY > rect.bottom - edge) delta = Math.ceil((latest.clientY - rect.bottom + edge) / 2);
        if (delta) {
          viewport.scrollTop += delta;
          update();
        }
      }
      frame = requestAnimationFrame(autoScroll);
    };
    const onMove = (e: PointerEvent) => {
      latest = e;
      update();
    };
    const onUp = () => {
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
      cancelAnimationFrame(frame);
      if (moved) {
        suppressClick = true;
        setTimeout(() => (suppressClick = false), 0);
        anchor = focusIndex;
      }
      marquee = null;
    };
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onUp);
    frame = requestAnimationFrame(autoScroll);
    viewport.focus({ preventScroll: true });
  }

  const marqueeStyle = $derived(
    marquee
      ? `left:${Math.min(marquee.x0, marquee.x1)}px;top:${Math.min(marquee.y0, marquee.y1)}px;width:${Math.abs(marquee.x1 - marquee.x0)}px;height:${Math.abs(marquee.y1 - marquee.y0)}px`
      : '',
  );

  // ---- actions ----

  async function run<T>(action: () => Promise<T>): Promise<T | undefined> {
    try {
      return await action();
    } catch (err) {
      toast(err instanceof Error ? err.message : 'The operation failed', 'error');
      return undefined;
    }
  }

  function open(entry: FileEntry) {
    if (isDir(entry)) go(entry.path);
    else download([entry.path]);
  }

  function openSelection() {
    const entries = selectedEntries.length > 0 ? selectedEntries : visible[focusIndex] ? [visible[focusIndex]] : [];
    if (entries.length === 1) open(entries[0]);
    else if (entries.length > 1) download(entries.map((e) => e.path));
  }

  function download(paths: string[]) {
    if (paths.length === 0) return;
    run(() => downloadPaths(agentId, paths));
  }

  async function transfer(mode: 'copy' | 'move', paths: string[], destination: string) {
    const result = await run(() => api.fileOp<{ paths: string[] }>(agentId, mode, { paths, destination }));
    if (!result) return false;
    const n = paths.length;
    toast(`${mode === 'copy' ? 'Copied' : 'Moved'} ${n} ${n === 1 ? 'item' : 'items'} to ${baseName(destination, separator)}`, 'success');
    await reload();
    return true;
  }

  // Clipboard for copy, cut and paste between folders.
  let clipboard = $state<{ mode: 'copy' | 'cut'; paths: string[] } | null>(null);
  const cutPaths = $derived(new Set(clipboard?.mode === 'cut' ? clipboard.paths : []));

  function toClipboard(mode: 'copy' | 'cut') {
    if (selected.size === 0) return;
    clipboard = { mode, paths: [...selected] };
    const n = selected.size;
    toast(`${n} ${n === 1 ? 'item' : 'items'} ${mode === 'copy' ? 'copied' : 'cut'}. Paste in any folder with ${modKey}+V.`, 'info');
  }

  async function paste(destination = listing?.path) {
    if (!clipboard || !destination) return;
    const { mode, paths } = clipboard;
    if (await transfer(mode === 'cut' ? 'move' : 'copy', paths, destination)) {
      if (mode === 'cut') clipboard = null;
    }
  }

  // Rename in place.
  let renaming = $state<string | null>(null);
  let renameValue = $state('');

  function startRename(entry: FileEntry | undefined) {
    if (!entry) return;
    menu = null;
    renaming = entry.path;
    renameValue = entry.name;
  }

  function selectStem(input: HTMLInputElement) {
    input.focus();
    const dot = input.value.lastIndexOf('.');
    input.setSelectionRange(0, dot > 0 ? dot : input.value.length);
  }

  async function commitRename() {
    const path = renaming;
    renaming = null;
    const entry = listing?.entries.find((e) => e.path === path);
    const name = renameValue.trim();
    if (!path || !entry || !name || name === entry.name) {
      viewport?.focus({ preventScroll: true });
      return;
    }
    const result = await run(() => api.fileOp<{ path: string }>(agentId, 'rename', { path, name }));
    if (result) {
      await reload();
      selected.clear();
      selected.add(result.path);
      const index = visible.findIndex((e) => e.path === result.path);
      if (index >= 0) {
        focusIndex = anchor = index;
        ensureVisible(index);
      }
    }
    viewport?.focus({ preventScroll: true });
  }

  // New folder.
  let newFolderOpen = $state(false);
  let newFolderName = $state('');
  let creating = $state(false);

  async function createFolder() {
    const name = newFolderName.trim();
    if (!listing || !name) return;
    creating = true;
    const path = joinPath(listing.path, name, separator);
    const result = await run(() => api.fileOp<{ path: string }>(agentId, 'mkdir', { path }));
    creating = false;
    if (!result) return;
    newFolderOpen = false;
    newFolderName = '';
    await reload();
    selected.clear();
    selected.add(result.path);
  }

  // Delete.
  let deleteOpen = $state(false);
  let deleting = $state(false);
  let toDelete = $state<FileEntry[]>([]);

  function confirmDelete() {
    if (selectedEntries.length === 0) return;
    toDelete = selectedEntries;
    menu = null;
    deleteOpen = true;
  }

  async function deleteSelected() {
    deleting = true;
    const paths = toDelete.map((e) => e.path);
    const result = await run(() => api.fileOp<{ deleted: number }>(agentId, 'delete', { paths }));
    deleting = false;
    if (!result) return;
    deleteOpen = false;
    toast(`Deleted ${result.deleted} ${result.deleted === 1 ? 'item' : 'items'}`, 'success');
    selected.clear();
    await reload();
    viewport?.focus({ preventScroll: true });
  }

  function copyPaths(paths: string[]) {
    navigator.clipboard?.writeText(paths.join('\n')).then(
      () => toast(paths.length === 1 ? 'Path copied' : `${paths.length} paths copied`, 'success'),
      () => toast('Could not access the clipboard', 'error'),
    );
  }

  // ---- uploads ----

  let fileInput: HTMLInputElement | undefined = $state();
  let folderInput: HTMLInputElement | undefined = $state();

  function parentOf(path: string): string {
    const i = path.lastIndexOf(separator);
    return i <= 0 ? separator : path.slice(0, i) || separator;
  }

  async function uploadTree(tree: DroppedTree, folder: string) {
    // Folders first, parents before children, so empty ones arrive too.
    const folders = [...new Set(tree.folders)].sort((a, b) => a.split('/').length - b.split('/').length);
    for (const relative of folders) {
      try {
        await api.fileOp(agentId, 'mkdir', { path: joinPath(folder, nativeRelative(relative, separator), separator) });
      } catch (err) {
        if (!(err instanceof ApiError && err.code === 'already_exists')) {
          toast(err instanceof Error ? err.message : 'Could not create a folder', 'error');
          return;
        }
      }
    }
    if (folders.length > 0) reload();
    if (tree.files.length === 0) return;
    enqueue(
      agentId,
      tree.files.map(({ file, relative }) => {
        const target = joinPath(folder, nativeRelative(relative, separator), separator);
        return { file, target, folder: parentOf(target) };
      }),
    );
  }

  function pickedFiles(list: FileList | null, withFolders: boolean) {
    if (!list || !listing) return;
    const files = Array.from(list).map((file) => ({
      file,
      relative: withFolders && file.webkitRelativePath ? file.webkitRelativePath : file.name,
    }));
    const folders = new Set<string>();
    for (const { relative } of files) {
      const parts = relative.split('/');
      for (let i = 1; i < parts.length; i++) folders.add(parts.slice(0, i).join('/'));
    }
    uploadTree({ files, folders: [...folders] }, listing.path);
  }

  // ---- drag and drop ----

  let dropFolder = $state<string | null>(null);
  let externalDrag = $state(false);
  let dragging = new Set<string>();
  let dropTimer = 0;

  function dragKind(event: DragEvent): 'internal' | 'external' | null {
    const types = event.dataTransfer?.types ?? [];
    if (types.includes(INTERNAL)) return 'internal';
    if (types.includes('Files')) return 'external';
    return null;
  }

  // dragleave fires on every child; a short timer is steadier.
  function markDrop(folder: string | null, external: boolean) {
    dropFolder = folder;
    externalDrag = external;
    clearTimeout(dropTimer);
    dropTimer = window.setTimeout(() => {
      dropFolder = null;
      externalDrag = false;
    }, 150);
  }

  function dragStart(event: DragEvent, entry: FileEntry, index: number) {
    if (!selected.has(entry.path)) selectOnly(index);
    const paths = [...selected];
    dragging = new Set(paths);
    const transfer = event.dataTransfer!;
    transfer.setData(INTERNAL, JSON.stringify({ agentId, paths }));
    transfer.setData('text/plain', paths.join('\n'));
    transfer.effectAllowed = 'copyMove';
    if (paths.length > 1) {
      const ghost = document.createElement('div');
      ghost.className = 'drag-ghost';
      ghost.textContent = `${paths.length} items`;
      document.body.appendChild(ghost);
      transfer.setDragImage(ghost, 12, 12);
      setTimeout(() => ghost.remove(), 0);
    }
  }

  function dragEnd() {
    dragging = new Set();
  }

  function dragOverFolder(event: DragEvent, folder: string) {
    const kind = dragKind(event);
    if (!kind || (kind === 'internal' && dragging.has(folder))) return;
    event.preventDefault();
    event.stopPropagation();
    event.dataTransfer!.dropEffect = kind === 'external' || event.altKey || event.ctrlKey ? 'copy' : 'move';
    markDrop(folder, kind === 'external');
  }

  function dragOverList(event: DragEvent) {
    if (dragKind(event) !== 'external' || !listing) return;
    event.preventDefault();
    event.dataTransfer!.dropEffect = 'copy';
    markDrop(listing.path, true);
  }

  function drop(event: DragEvent, folder: string | undefined) {
    const kind = dragKind(event);
    if (!kind || !folder) return;
    event.preventDefault();
    event.stopPropagation();
    dropFolder = null;
    externalDrag = false;
    if (kind === 'external') {
      // readDrop must run before the handler returns.
      readDrop(event.dataTransfer!).then(
        (tree) => uploadTree(tree, folder),
        () => toast('Could not read the dropped files', 'error'),
      );
      return;
    }
    let payload: { agentId: string; paths: string[] };
    try {
      payload = JSON.parse(event.dataTransfer!.getData(INTERNAL));
    } catch {
      return;
    }
    if (payload.agentId !== agentId) {
      toast('Moving files between agents is not supported', 'error');
      return;
    }
    const paths = payload.paths.filter((p) => p !== folder && parentOf(p) !== folder);
    if (paths.length > 0) transfer(event.altKey || event.ctrlKey ? 'copy' : 'move', paths, folder);
  }

  // ---- context menu ----

  let menu = $state<{ x: number; y: number; entry: FileEntry | null } | null>(null);

  function openMenu(event: MouseEvent, entry: FileEntry | null, index = -1) {
    event.preventDefault();
    event.stopPropagation();
    if (entry && !selected.has(entry.path)) selectOnly(index);
    if (!entry) selected.clear();
    const width = 230;
    const height = entry ? 330 : 250;
    menu = {
      x: Math.min(event.clientX, window.innerWidth - width - 8),
      y: Math.max(8, Math.min(event.clientY, window.innerHeight - (compact.current ? 450 : height) - 8)),
      entry,
    };
  }

  function menuAction(action: () => void) {
    // The action runs first: it reads the menu's entry, which closing clears.
    return () => {
      action();
      menu = null;
    };
  }

  // ---- keyboard ----

  const modKey = navigator.platform.toLowerCase().includes('mac') ? '⌘' : 'Ctrl';
  let typeahead = '';
  let typeaheadTimer = 0;

  function onKeydown(event: KeyboardEvent) {
    if (renaming || (event.target as HTMLElement).tagName === 'INPUT') return;
    const mod = event.metaKey || event.ctrlKey;
    const n = visible.length;
    const move = (to: number) => {
      event.preventDefault();
      if (n === 0) return;
      const next = Math.max(0, Math.min(n - 1, to));
      if (event.shiftKey) {
        if (anchor < 0) anchor = focusIndex < 0 ? next : focusIndex;
        selectRange(anchor, next, false);
      } else selectOnly(next);
      ensureVisible(next);
    };

    if ((event.altKey || event.metaKey) && event.key === 'ArrowUp') {
      event.preventDefault();
      goUp();
    } else if ((event.altKey || event.metaKey) && event.key === 'ArrowDown') {
      event.preventDefault();
      openSelection();
    } else if (event.key === 'ArrowDown') move(focusIndex < 0 ? 0 : focusIndex + 1);
    else if (event.key === 'ArrowUp') move(focusIndex < 0 ? n - 1 : focusIndex - 1);
    else if (event.key === 'PageDown') move(focusIndex + Math.floor(viewportHeight / rowHeight));
    else if (event.key === 'PageUp') move(focusIndex - Math.floor(viewportHeight / rowHeight));
    else if (event.key === 'Home') move(0);
    else if (event.key === 'End') move(n - 1);
    else if (event.key === 'Enter') {
      event.preventDefault();
      openSelection();
    } else if (event.key === 'Delete' || (event.key === 'Backspace' && mod)) {
      event.preventDefault();
      confirmDelete();
    } else if (event.key === 'Backspace') {
      event.preventDefault();
      goUp();
    } else if (event.key === 'F2') {
      event.preventDefault();
      if (selectedEntries.length === 1) startRename(selectedEntries[0]);
    } else if (mod && event.key.toLowerCase() === 'a') {
      event.preventDefault();
      selectAll();
    } else if (mod && (event.key.toLowerCase() === 'c' || event.key.toLowerCase() === 'x')) {
      // Not prevented: the native copy event may still put the paths on the
      // system clipboard as text.
      toClipboard(event.key.toLowerCase() === 'c' ? 'copy' : 'cut');
    } else if (mod && event.key.toLowerCase() === 'v') {
      // The paste event carries files copied in the operating system; when the
      // browser sends none, paste what was copied here.
      clearTimeout(pasteFallback);
      if (clipboard) pasteFallback = window.setTimeout(() => paste(), 120);
    } else if (event.key === 'Escape') {
      menu = null;
      selected.clear();
    } else if (event.key.length === 1 && !mod && !event.altKey) {
      // Type the start of a name to jump to it.
      typeahead += event.key.toLowerCase();
      clearTimeout(typeaheadTimer);
      typeaheadTimer = window.setTimeout(() => (typeahead = ''), 800);
      const index = visible.findIndex((e) => e.name.toLowerCase().startsWith(typeahead));
      if (index >= 0) {
        selectOnly(index);
        ensureVisible(index);
      }
    }
  }

  // Copy, cut and paste go through clipboard events so files copied in the
  // operating system can be pasted as uploads.
  let pasteFallback = 0;

  function onCopy(event: ClipboardEvent) {
    if (renaming || selected.size === 0 || (event.target as HTMLElement).tagName === 'INPUT') return;
    event.preventDefault();
    event.clipboardData?.setData('text/plain', [...selected].join('\n'));
  }

  function onPaste(event: ClipboardEvent) {
    if (renaming || (event.target as HTMLElement).tagName === 'INPUT' || !listing) return;
    clearTimeout(pasteFallback);
    const files = event.clipboardData?.files;
    if (files && files.length > 0) {
      event.preventDefault();
      pickedFiles(files, false);
      return;
    }
    if (clipboard) {
      event.preventDefault();
      paste();
    }
  }

  // ---- path bar ----

  let editingPath = $state(false);
  let pathDraft = $state('');

  function editPath() {
    pathDraft = listing?.path ?? '';
    editingPath = true;
  }

  function focusInput(input: HTMLInputElement) {
    input.focus();
    input.select();
  }

  function submitPath() {
    editingPath = false;
    const path = pathDraft.trim();
    if (path && path !== listing?.path) go(path);
  }

  const columns: { key: SortKey; label: string; className: string }[] = [
    { key: 'name', label: 'Name', className: 'name' },
    { key: 'size', label: 'Size', className: 'size' },
    { key: 'modified', label: 'Modified', className: 'modified' },
  ];
</script>

<svelte:window
  onpointerdown={(event) => {
    if (menu && !(event.target as HTMLElement).closest('.menu')) menu = null;
  }}
  onkeydown={(event) => {
    if (menu && event.key === 'Escape') menu = null;
  }}
  onblur={() => (menu = null)}
/>

<div class="browser">
  <div class="toolbar">
    <div class="nav">
      <button class="btn ghost sm icon" title="Parent folder ({modKey}+↑)" disabled={!listing?.parent} onclick={goUp}><Icon name="arrowUp" size={15} /></button>
      <button class="btn ghost sm icon" title="Home folder" onclick={() => go('')}><Icon name="home" size={15} /></button>
      <button class="btn ghost sm icon" title="Refresh" onclick={reload}><Icon name="refresh" size={15} /></button>
    </div>

    {#if editingPath}
      <form class="pathbar" onsubmit={(e) => (e.preventDefault(), submitPath())}>
        <input
          class="input mono sm"
          bind:value={pathDraft}
          use:focusInput
          onblur={() => (editingPath = false)}
          onkeydown={(e) => e.key === 'Escape' && (editingPath = false)}
          aria-label="Folder path"
          spellcheck="false"
        />
      </form>
    {:else}
      <div class="pathbar crumbs">
        {#each crumbs as crumb, i (crumb.path)}
          {#if i > 0}<Icon name="chevronRight" size={12} />{/if}
          <button
            class={['crumb', { drop: dropFolder === crumb.path, current: i === crumbs.length - 1 }]}
            onclick={() => go(crumb.path)}
            ondragover={(e) => dragOverFolder(e, crumb.path)}
            ondrop={(e) => drop(e, crumb.path)}
          >
            {crumb.name}
          </button>
        {/each}
        <button class="edit" title="Type a path" aria-label="Edit path" onclick={editPath}></button>
      </div>
    {/if}

    <div class="search">
      <Icon name="search" size={13} />
      <input class="input sm" placeholder="Filter" bind:value={filter} aria-label="Filter this folder" />
    </div>
    <button
      class={['btn ghost sm icon', { on: showHidden }]}
      title={showHidden ? 'Hide hidden files' : `Show hidden files (${hiddenCount})`}
      onclick={toggleHidden}
    >
      <Icon name={showHidden ? 'eye' : 'eyeOff'} size={15} />
    </button>
    <button class="btn sm" onclick={() => ((newFolderName = ''), (newFolderOpen = true))}><Icon name="folderPlus" size={14} /> New folder</button>
    <button class="btn sm primary" onclick={() => fileInput?.click()}><Icon name="upload" size={14} /> Upload</button>
    <button class="btn sm" title="Upload a folder" onclick={() => folderInput?.click()}><Icon name="folder" size={14} /></button>
    <input type="file" multiple hidden bind:this={fileInput} onchange={(e) => (pickedFiles(e.currentTarget.files, false), (e.currentTarget.value = ''))} />
    <input
      type="file"
      hidden
      bind:this={folderInput}
      {...{ webkitdirectory: true }}
      onchange={(e) => (pickedFiles(e.currentTarget.files, true), (e.currentTarget.value = ''))}
    />
  </div>

  {#if error}
    <div class="error"><Icon name="alert" size={15} /> {error} <button class="btn ghost sm" onclick={reload}>Retry</button></div>
  {/if}

  <div class="header" role="presentation">
    {#each columns as column (column.key)}
      <button class={['col', column.className, { sorted: sortKey === column.key }]} onclick={() => sortBy(column.key)}>
        {column.label}
        {#if sortKey === column.key}<Icon name={ascending ? 'chevronDown' : 'arrowUp'} size={11} />{/if}
      </button>
    {/each}
    <span class="col mode">Permissions</span>
  </div>

  <div
    class={['list', { dragover: externalDrag && dropFolder === listing?.path }]}
    role="listbox"
    aria-label="Files"
    aria-multiselectable="true"
    tabindex="0"
    bind:this={viewport}
    bind:clientHeight={viewportHeight}
    onscroll={() => (scrollTop = viewport?.scrollTop ?? 0)}
    onpointerdown={startMarquee}
    onclick={clickBackground}
    oncontextmenu={(e) => openMenu(e, null)}
    onkeydown={onKeydown}
    oncopy={onCopy}
    oncut={onCopy}
    onpaste={onPaste}
    ondragover={dragOverList}
    ondrop={(e) => drop(e, listing?.path)}
  >
    {#if loading}<div class="loading"></div>{/if}
    <div class="canvas" style:height="{visible.length * rowHeight}px">
      {#each windowed as { entry, index } (entry.path)}
        <!-- Keyboard handling lives on the listbox. -->
        <!-- svelte-ignore a11y_click_events_have_key_events -->
        <div
          class={[
            'row',
            {
              selected: selected.has(entry.path),
              focused: index === focusIndex,
              cut: cutPaths.has(entry.path),
              drop: dropFolder === entry.path,
            },
          ]}
          style:top="{index * rowHeight}px"
          style:height="{rowHeight}px"
          role="option"
          aria-label={entry.name}
          aria-selected={selected.has(entry.path)}
          tabindex="-1"
          onclick={(e) => clickRow(e, index)}
          ondblclick={() => open(entry)}
          oncontextmenu={(e) => openMenu(e, entry, index)}
          ondragover={isDir(entry) ? (e) => dragOverFolder(e, entry.path) : undefined}
          ondrop={isDir(entry) ? (e) => drop(e, entry.path) : undefined}
        >
          <div class="cell name">
            {#if renaming === entry.path}
              <Icon name={iconFor(entry)} size={16} />
              <input
                class="input sm rename"
                bind:value={renameValue}
                use:selectStem
                onkeydown={(e) => {
                  if (e.key === 'Enter') commitRename();
                  if (e.key === 'Escape') {
                    renaming = null;
                    viewport?.focus({ preventScroll: true });
                  }
                }}
                onblur={commitRename}
                aria-label="New name"
                spellcheck="false"
              />
            {:else}
              <span
                class={['handle', iconFor(entry)]}
                draggable="true"
                role="presentation"
                ondragstart={(e) => dragStart(e, entry, index)}
                ondragend={dragEnd}
              >
                <Icon name={iconFor(entry)} size={16} />
                <span class="label truncate" title={entry.name}>{entry.name}</span>
              </span>
              {#if entry.kind === 'symlink'}
                <span class="link truncate" title={entry.link_target}>→ {entry.link_target}</span>
              {/if}
            {/if}
          </div>
          <div class="cell size">{isDir(entry) ? '' : bytes(entry.size)}</div>
          <div class="cell modified" title={dateTime(entry.modified)}>{entry.modified ? relativeTime(entry.modified, clock.now) : ''}</div>
          <div class="cell mode mono">{entry.mode ?? ''}</div>
        </div>
      {/each}
      {#if marquee}<div class="marquee" style={marqueeStyle}></div>{/if}
    </div>

    {#if listing && !loading && visible.length === 0}
      <div class="empty">
        <Icon name={filter ? 'search' : 'folder'} size={28} />
        {#if filter}
          <p>Nothing here matches “{filter}”.</p>
        {:else if listing.entries.length > 0}
          <p>Only hidden files here. <button class="linkish" onclick={toggleHidden}>Show them</button></p>
        {:else}
          <p>This folder is empty.</p>
          <p class="small muted">Drop files here or use Upload.</p>
        {/if}
      </div>
    {/if}

    {#if externalDrag && dropFolder === listing?.path}
      <div class="drop-hint"><Icon name="upload" size={18} /> Drop to upload to <strong>{baseName(listing?.path ?? '', separator)}</strong></div>
    {/if}
  </div>

  <div class="status">
    {#if selected.size > 0}
      <span><strong>{selected.size}</strong> selected{selectedSize > 0 ? ` · ${bytes(selectedSize)}` : ''}</span>
      <div class="actions">
        {#if compact.current && selectedEntries.length === 1 && isDir(selectedEntries[0])}
          <button class="btn sm" onclick={() => open(selectedEntries[0])}>Open folder</button>
        {/if}
        <button class="btn ghost sm" onclick={() => download([...selected])}><Icon name="download" size={13} /> Download</button>
        {#if selected.size === 1}
          <button class="btn ghost sm" onclick={() => startRename(selectedEntries[0])}><Icon name="edit" size={13} /> Rename</button>
        {/if}
        <button class="btn ghost sm" onclick={() => toClipboard('copy')}><Icon name="copy" size={13} /> Copy</button>
        <button class="btn ghost sm" onclick={() => toClipboard('cut')}><Icon name="scissors" size={13} /> Cut</button>
        <button class="btn ghost sm danger-text" onclick={confirmDelete}><Icon name="trash" size={13} /> Delete</button>
      </div>
    {:else}
      <span class="muted">
        {visible.length} {visible.length === 1 ? 'item' : 'items'}
        {#if !showHidden && hiddenCount > 0}· {hiddenCount} hidden{/if}
        {#if listing?.truncated}· showing the first {listing.entries.length}{/if}
      </span>
      <span class="small muted hints">Drag to select an area · {modKey}/Shift+click to multi-select · Drop files to upload</span>
    {/if}
    {#if clipboard}
      <button class="btn sm" onclick={() => paste()}>
        <Icon name="paste" size={13} /> Paste {clipboard.paths.length} {clipboard.paths.length === 1 ? 'item' : 'items'}
      </button>
    {/if}
  </div>
</div>

{#if menu}
  {@const entry = menu.entry}
  <div class="menu" style:left="{menu.x}px" style:top="{menu.y}px" role="menu">
    {#if entry}
      {#if selected.size <= 1}
        <button role="menuitem" onclick={menuAction(() => open(entry))}><Icon name={isDir(entry) ? 'folder' : 'download'} size={14} /> {isDir(entry) ? 'Open' : 'Download'}</button>
      {/if}
      {#if selected.size > 1 || isDir(entry)}
        <button role="menuitem" onclick={menuAction(() => download([...selected]))}><Icon name="download" size={14} /> Download{selected.size > 1 || isDir(entry) ? ' as zip' : ''}</button>
      {/if}
      {#if selected.size === 1}
        <button role="menuitem" onclick={menuAction(() => startRename(entry))}><Icon name="edit" size={14} /> Rename <kbd>F2</kbd></button>
      {/if}
      <hr />
      <button role="menuitem" onclick={menuAction(() => toClipboard('copy'))}><Icon name="copy" size={14} /> Copy <kbd>{modKey}C</kbd></button>
      <button role="menuitem" onclick={menuAction(() => toClipboard('cut'))}><Icon name="scissors" size={14} /> Cut <kbd>{modKey}X</kbd></button>
      {#if clipboard && isDir(entry) && selected.size === 1}
        <button role="menuitem" onclick={menuAction(() => paste(entry.path))}><Icon name="paste" size={14} /> Paste into folder</button>
      {/if}
      <button role="menuitem" onclick={menuAction(() => copyPaths([...selected]))}><Icon name="link" size={14} /> Copy path{selected.size > 1 ? 's' : ''}</button>
      <hr />
      <button role="menuitem" class="danger-text" onclick={menuAction(confirmDelete)}><Icon name="trash" size={14} /> Delete <kbd>Del</kbd></button>
    {:else}
      <button role="menuitem" onclick={menuAction(() => ((newFolderName = ''), (newFolderOpen = true)))}><Icon name="folderPlus" size={14} /> New folder</button>
      <button role="menuitem" onclick={menuAction(() => fileInput?.click())}><Icon name="upload" size={14} /> Upload files</button>
      <button role="menuitem" onclick={menuAction(() => folderInput?.click())}><Icon name="folder" size={14} /> Upload folder</button>
      {#if clipboard}
        <button role="menuitem" onclick={menuAction(() => paste())}><Icon name="paste" size={14} /> Paste <kbd>{modKey}V</kbd></button>
      {/if}
      <hr />
      <button role="menuitem" onclick={menuAction(selectAll)}><Icon name="check" size={14} /> Select all <kbd>{modKey}A</kbd></button>
      <button role="menuitem" onclick={menuAction(() => listing && copyPaths([listing.path]))}><Icon name="link" size={14} /> Copy folder path</button>
      <button role="menuitem" onclick={menuAction(reload)}><Icon name="refresh" size={14} /> Refresh</button>
    {/if}
  </div>
{/if}

<Modal bind:open={newFolderOpen} title="New folder">
  <form id="new-folder" onsubmit={(e) => (e.preventDefault(), createFolder())}>
    <label class="field">
      <span class="small muted">In {listing?.path}</span>
      <input class="input" bind:value={newFolderName} placeholder="Folder name" use:focusInput spellcheck="false" />
    </label>
  </form>
  {#snippet footer()}
    <button class="btn ghost" onclick={() => (newFolderOpen = false)}>Cancel</button>
    <button class="btn primary" form="new-folder" type="submit" disabled={creating || !newFolderName.trim()}>Create</button>
  {/snippet}
</Modal>

<Modal bind:open={deleteOpen} title={toDelete.length === 1 ? `Delete “${toDelete[0]?.name}”?` : `Delete ${toDelete.length} items?`}>
  <p>
    {toDelete.length === 1 ? 'This item' : 'These items'} will be permanently deleted from <strong>{agentId}</strong>{toDelete.some(isDir)
      ? ', including everything inside the folders'
      : ''}. This cannot be undone.
  </p>
  {#if toDelete.length > 1}
    <ul class="delete-list">
      {#each toDelete.slice(0, 6) as entry (entry.path)}
        <li><Icon name={iconFor(entry)} size={13} /> <span class="truncate">{entry.name}</span></li>
      {/each}
      {#if toDelete.length > 6}<li class="muted">and {toDelete.length - 6} more</li>{/if}
    </ul>
  {/if}
  {#snippet footer()}
    <button class="btn ghost" onclick={() => (deleteOpen = false)}>Cancel</button>
    <button class="btn danger" disabled={deleting} onclick={deleteSelected}>Delete permanently</button>
  {/snippet}
</Modal>

<UploadQueue />

<style>
  .browser {
    display: flex;
    flex-direction: column;
    height: 100%;
    min-height: 420px;
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: var(--radius);
    overflow: hidden;
  }
  .toolbar {
    flex-wrap: wrap;
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 8px 10px;
    border-bottom: 1px solid var(--border);
  }
  .nav {
    display: flex;
    gap: 2px;
  }
  .pathbar {
    flex: 1;
    min-width: min(160px, 100%);
    display: flex;
    align-items: center;
  }
  .pathbar .input {
    width: 100%;
  }
  .crumbs {
    position: relative;
    gap: 2px;
    height: 30px;
    padding: 0 4px;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
    background: var(--bg-elev);
    overflow: hidden;
    color: var(--muted);
  }
  .crumb {
    position: relative;
    z-index: 1;
    flex-shrink: 1;
    min-width: 0;
    max-width: 220px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    padding: 3px 6px;
    border: 1px dashed transparent;
    border-radius: 5px;
    background: none;
    color: var(--text-2);
    font: inherit;
    font-size: 12.5px;
    cursor: pointer;
  }
  .crumb:hover {
    background: var(--surface-3);
    color: var(--text);
  }
  .crumb.current {
    color: var(--text);
    font-weight: 600;
  }
  .crumb.drop {
    border-color: var(--accent);
    background: var(--accent-soft);
  }
  .edit {
    position: absolute;
    inset: 0;
    background: none;
    border: none;
    cursor: text;
  }
  .search {
    position: relative;
    display: flex;
    align-items: center;
    color: var(--muted);
  }
  .search :global(svg) {
    position: absolute;
    left: 8px;
    pointer-events: none;
  }
  .search .input {
    width: 150px;
    padding-left: 26px;
  }
  .input.sm {
    height: 30px;
    font-size: 12.5px;
  }
  .btn.on {
    color: var(--accent);
  }
  .error {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 8px 12px;
    background: var(--danger-soft);
    color: var(--danger);
    font-size: 13px;
  }
  .header,
  .row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 96px 150px 110px;
    align-items: center;
  }
  .header {
    padding: 0 12px 0 10px;
    height: 32px;
    border-bottom: 1px solid var(--border);
    font-size: 11.5px;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--muted);
  }
  .col {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    background: none;
    border: none;
    color: inherit;
    font: inherit;
    letter-spacing: inherit;
    text-transform: inherit;
    cursor: pointer;
    padding: 0 8px;
    height: 100%;
  }
  .col.sorted {
    color: var(--text);
  }
  .col.size,
  .cell.size {
    justify-content: flex-end;
    text-align: right;
  }
  .list {
    position: relative;
    flex: 1;
    min-height: 0;
    overflow-y: auto;
    outline: none;
    user-select: none;
    -webkit-user-select: none;
  }
  .list.dragover {
    box-shadow: inset 0 0 0 2px var(--accent);
    background: var(--accent-soft);
  }
  .canvas {
    position: relative;
    min-height: 100%;
  }
  .loading {
    position: sticky;
    top: 0;
    height: 2px;
    z-index: 2;
    background: linear-gradient(90deg, transparent, var(--accent), transparent);
    background-size: 50% 100%;
    animation: slide 1s linear infinite;
  }
  @keyframes slide {
    from {
      background-position: -50% 0;
    }
    to {
      background-position: 150% 0;
    }
  }
  .row {
    position: absolute;
    left: 0;
    right: 0;
    padding: 0 12px 0 10px;
    font-size: 13px;
    border-radius: 0;
    cursor: default;
    border: 1px solid transparent;
  }
  .row:hover {
    background: var(--surface-2);
  }
  .row.selected {
    background: var(--accent-soft);
  }
  .list:focus-visible .row.focused {
    border-color: var(--accent);
  }
  .row.cut {
    opacity: 0.5;
  }
  .row.drop {
    background: var(--accent-soft);
    border-color: var(--accent);
    border-style: dashed;
  }
  .cell {
    display: flex;
    align-items: center;
    min-width: 0;
    padding: 0 8px;
    color: var(--muted);
    font-size: 12.5px;
    white-space: nowrap;
  }
  .cell.name {
    gap: 8px;
    color: var(--text);
    font-size: 13px;
  }
  .handle {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
    max-width: 100%;
    cursor: default;
  }
  .handle :global(svg) {
    flex-shrink: 0;
    color: var(--muted);
  }
  .handle.folder :global(svg) {
    color: var(--accent);
  }
  .handle.image :global(svg) {
    color: var(--success);
  }
  .handle.archive :global(svg) {
    color: var(--orange);
  }
  .handle.fileCode :global(svg) {
    color: var(--info);
  }
  .link {
    color: var(--muted);
    font-size: 12px;
    min-width: 0;
  }
  .rename {
    flex: 1;
    height: 26px;
  }
  .cell.mode {
    font-size: 11.5px;
  }
  .marquee {
    position: absolute;
    border: 1px solid var(--accent);
    background: var(--accent-soft);
    border-radius: 2px;
    pointer-events: none;
    z-index: 3;
  }
  .empty {
    position: absolute;
    inset: 0;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 4px;
    color: var(--muted);
    pointer-events: none;
  }
  .empty p {
    margin: 4px 0 0;
  }
  .empty button {
    pointer-events: auto;
  }
  .linkish {
    background: none;
    border: none;
    padding: 0;
    color: var(--accent);
    font: inherit;
    cursor: pointer;
  }
  .drop-hint {
    position: absolute;
    left: 50%;
    bottom: 18px;
    transform: translateX(-50%);
    display: inline-flex;
    align-items: center;
    gap: 8px;
    padding: 8px 14px;
    border-radius: 999px;
    background: var(--accent);
    color: var(--accent-text);
    font-size: 13px;
    box-shadow: var(--shadow);
    pointer-events: none;
    z-index: 4;
  }
  .status {
    flex-wrap: wrap;
    display: flex;
    align-items: center;
    gap: 10px;
    min-height: 40px;
    padding: 4px 10px 4px 14px;
    border-top: 1px solid var(--border);
    font-size: 12.5px;
  }
  .actions {
    flex-wrap: wrap;
    display: flex;
    gap: 2px;
    flex: 1;
  }
  .hints {
    flex: 1;
    text-align: right;
  }
  .danger-text {
    color: var(--danger) !important;
  }
  .menu {
    position: fixed;
    z-index: 60;
    width: 230px;
    padding: 5px;
    background: var(--surface);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius);
    box-shadow: var(--shadow);
  }
  .menu button {
    display: flex;
    align-items: center;
    gap: 9px;
    width: 100%;
    padding: 7px 9px;
    border: none;
    border-radius: 6px;
    background: none;
    color: var(--text);
    font: inherit;
    font-size: 13px;
    text-align: left;
    cursor: pointer;
  }
  .menu button:hover {
    background: var(--accent-soft);
  }
  .menu kbd {
    margin-left: auto;
    font-family: var(--font-sans);
    font-size: 11px;
    color: var(--muted);
  }
  .menu hr {
    border: none;
    border-top: 1px solid var(--border);
    margin: 4px 2px;
  }
  .field {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .delete-list {
    list-style: none;
    margin: 10px 0 0;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    background: var(--bg-elev);
    font-size: 12.5px;
  }
  .delete-list li {
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 2px 0;
  }
  :global(.drag-ghost) {
    position: fixed;
    top: -100px;
    left: -100px;
    padding: 4px 10px;
    border-radius: 999px;
    background: var(--accent);
    color: var(--accent-text);
    font: 600 12px var(--font-sans);
  }
  @media (max-width: 900px) {
    .header,
    .row {
      grid-template-columns: minmax(0, 1fr) 80px;
    }
    .col.modified,
    .col.mode,
    .cell.modified,
    .cell.mode,
    .hints {
      display: none;
    }
    .browser {
      overflow-y: auto;
    }
    .toolbar, .status {
      padding: 6px;
      gap: 4px;
    }
    .pathbar {
      flex-basis: 100%;
      order: -1;
    }
    .crumbs, .crumb, .header {
      min-height: 44px;
    }
    .search {
      flex: 1;
      min-width: 84px;
    }
    .search .input {
      width: 100%;
    }
    .input.sm {
      font-size: 16px;
    }
    .list {
      min-height: 144px;
    }
    .actions {
      flex-basis: 100%;
    }
    .menu {
      max-height: calc(100dvh - 16px);
      overflow-y: auto;
    }
    .menu button {
      min-height: 44px;
    }
  }
</style>
