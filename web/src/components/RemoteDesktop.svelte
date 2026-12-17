<script lang="ts">
  import { onMount } from 'svelte';
  import { openSession, type RemoteSession, type SessionEndInfo } from '../lib/remote-session';
  import Icon from './Icon.svelte';
  import Modal from './Modal.svelte';

  let { agentId }: { agentId: string } = $props();

  type Phase = 'connecting' | 'connected' | 'ended';
  type Scale = 'auto' | 'full' | 'half';
  interface RemoteDisplay {
    id: number;
    name: string;
    width: number;
    height: number;
    scale: number;
    primary: boolean;
  }

  const SETTINGS_KEY = 'rc.desktop.settings';
  const qualities = [
    { label: 'Low', value: 40 },
    { label: 'Balanced', value: 70 },
    { label: 'High', value: 90 },
  ];
  const saved = (() => {
    try {
      return JSON.parse(localStorage.getItem(SETTINGS_KEY) ?? '{}');
    } catch {
      return {};
    }
  })();

  let phase = $state<Phase>('connecting');
  let endMessage = $state('');
  let notice = $state('');
  let frameWidth = $state(0);
  let frameHeight = $state(0);
  let displays = $state<RemoteDisplay[]>([]);
  let displayId = $state<number | null>(null);
  let quality = $state<number>(saved.quality ?? 70);
  let fps = $state<number>(saved.fps ?? 30);
  let scale = $state<Scale>(saved.scale ?? 'auto');
  let fit = $state<boolean>(saved.fit ?? true);
  let control = $state(true);
  let focused = $state(false);
  let fullscreen = $state(false);
  let stats = $state({ fps: 0, kbps: 0 });
  let pasteOpen = $state(false);
  let pasteText = $state('');
  let keysOpen = $state(false);

  let root: HTMLDivElement | undefined = $state();
  let viewport: HTMLDivElement | undefined = $state();
  let canvas: HTMLCanvasElement | undefined = $state();
  let viewportWidth = $state(0);
  let viewportHeight = $state(0);
  let ctx: CanvasRenderingContext2D | null = null;
  let session = $state.raw<RemoteSession | null>(null);
  // Frames are decoded in parallel but drawn in order.
  let drawChain: Promise<void> = Promise.resolve();
  let frames = 0;
  let bytes = 0;

  $effect(() => {
    localStorage.setItem(SETTINGS_KEY, JSON.stringify({ quality, fps, scale, fit }));
  });

  // CSS size of the screen image.
  const shown = $derived.by(() => {
    if (!frameWidth || !frameHeight) return { width: 0, height: 0 };
    if (!fit) return { width: frameWidth, height: frameHeight };
    const ratio = Math.min(viewportWidth / frameWidth, viewportHeight / frameHeight);
    return { width: Math.floor(frameWidth * ratio), height: Math.floor(frameHeight * ratio) };
  });

  function describe(info: SessionEndInfo): string {
    return info.error ?? (info.reason === 'closed' ? 'Disconnected' : 'Session closed');
  }

  function onData(data: Uint8Array<ArrayBuffer>) {
    if (data.byteLength < 8 || data[0] !== 1) return;
    bytes += data.byteLength;
    const view = new DataView(data.buffer, data.byteOffset, data.byteLength);
    const last = (data[1] & 1) === 1;
    const seq = view.getUint32(2, true);
    const count = view.getUint16(6, true);
    const rects: { x: number; y: number; image: Promise<ImageBitmap> }[] = [];
    let offset = 8;
    for (let i = 0; i < count && offset + 12 <= data.byteLength; i++) {
      const x = view.getUint16(offset, true);
      const y = view.getUint16(offset + 2, true);
      const length = view.getUint32(offset + 8, true);
      offset += 12;
      const blob = new Blob([data.subarray(offset, offset + length)], { type: 'image/jpeg' });
      offset += length;
      rects.push({ x, y, image: createImageBitmap(blob) });
    }
    drawChain = drawChain
      .then(async () => {
        for (const rect of rects) {
          const image = await rect.image;
          ctx?.drawImage(image, rect.x, rect.y);
          image.close();
        }
        if (last) {
          frames++;
          session?.sendControl({ type: 'ack', seq });
        }
      })
      .catch(() => {
        // A corrupt rectangle: ask for a whole frame.
        if (last) session?.sendControl({ type: 'ack', seq });
        session?.sendControl({ type: 'refresh' });
      });
  }

  function onControl(message: Record<string, unknown>) {
    if (message.type === 'init') {
      const width = Number(message.width);
      const height = Number(message.height);
      drawChain = drawChain.then(() => {
        frameWidth = width;
        frameHeight = height;
        if (canvas) {
          canvas.width = width;
          canvas.height = height;
        }
      });
      displays = (message.displays as RemoteDisplay[]) ?? [];
      displayId = Number(message.display);
      phase = 'connected';
    } else if (message.type === 'notice') {
      notice = String(message.message ?? '');
    }
  }

  async function connect() {
    session?.close();
    session = null;
    phase = 'connecting';
    endMessage = '';
    notice = '';
    drawChain = Promise.resolve();
    try {
      const current = await openSession(
        agentId,
        'desktop',
        { quality, fps, scale, ...(displayId !== null ? { display: displayId } : {}) },
        {
          onData,
          onControl,
          onEnd: (info) => {
            if (session !== current) return;
            phase = 'ended';
            endMessage = describe(info);
            session = null;
          },
        },
      );
      session = current;
    } catch (err) {
      phase = 'ended';
      endMessage = err instanceof Error ? err.message : 'Could not start the session';
    }
  }

  function disconnect() {
    session?.close();
    session = null;
    phase = 'ended';
    endMessage = 'Disconnected';
  }

  function applySettings(change: Record<string, unknown>) {
    session?.sendControl({ type: 'settings', ...change });
  }

  // ---- input ----

  let pendingMove: { x: number; y: number; buttons: number } | null = null;
  let moveFrame = 0;
  let wheelX = 0;
  let wheelY = 0;

  function framePoint(event: PointerEvent | WheelEvent) {
    const rect = canvas!.getBoundingClientRect();
    return {
      x: ((event.clientX - rect.left) * frameWidth) / rect.width,
      y: ((event.clientY - rect.top) * frameHeight) / rect.height,
    };
  }

  function flushMove() {
    cancelAnimationFrame(moveFrame);
    moveFrame = 0;
    if (pendingMove) session?.sendControl({ type: 'pointer', ...pendingMove });
    pendingMove = null;
  }

  function onPointer(event: PointerEvent) {
    if (!control || !session || !frameWidth) return;
    const point = framePoint(event);
    if (event.type === 'pointermove') {
      pendingMove = { ...point, buttons: event.buttons };
      if (!moveFrame) moveFrame = requestAnimationFrame(flushMove);
      return;
    }
    event.preventDefault();
    if (event.type === 'pointerdown') {
      canvas?.focus({ preventScroll: true });
      canvas?.setPointerCapture(event.pointerId);
    }
    pendingMove = null;
    flushMove();
    session.sendControl({ type: 'pointer', ...point, buttons: event.buttons });
  }

  function onWheel(event: WheelEvent) {
    if (!control || !session) return;
    event.preventDefault();
    const unit = event.deltaMode === 1 ? 1 / 3 : event.deltaMode === 2 ? 3 : 1 / 100;
    wheelX += event.deltaX * unit;
    wheelY += event.deltaY * unit;
    const dx = Math.trunc(wheelX);
    const dy = Math.trunc(wheelY);
    if (dx || dy) {
      wheelX -= dx;
      wheelY -= dy;
      flushMove();
      session.sendControl({ type: 'wheel', dx, dy });
    }
  }

  function onKey(event: KeyboardEvent) {
    if (!control || !session) return;
    // Leave fullscreen with Shift+Escape, like the terminal.
    if (event.type === 'keydown' && event.key === 'Escape' && event.shiftKey && fullscreen) return;
    event.preventDefault();
    session.sendControl({
      type: 'key',
      key: event.key,
      code: event.code,
      down: event.type === 'keydown',
      repeat: event.repeat,
    });
  }

  function releaseAll() {
    session?.sendControl({ type: 'release_all' });
  }

  function sendCombo(keys: [string, string][]) {
    if (!session) return;
    for (const [key, code] of keys) session.sendControl({ type: 'key', key, code, down: true });
    for (const [key, code] of [...keys].reverse()) session.sendControl({ type: 'key', key, code, down: false });
    keysOpen = false;
    canvas?.focus({ preventScroll: true });
  }

  const combos: { label: string; keys: [string, string][] }[] = [
    { label: 'Ctrl + Alt + Delete', keys: [['Control', 'ControlLeft'], ['Alt', 'AltLeft'], ['Delete', 'Delete']] },
    { label: 'Alt + Tab', keys: [['Alt', 'AltLeft'], ['Tab', 'Tab']] },
    { label: 'Alt + F4', keys: [['Alt', 'AltLeft'], ['F4', 'F4']] },
    { label: 'Super / Windows / ⌘', keys: [['Meta', 'MetaLeft']] },
    { label: 'Escape', keys: [['Escape', 'Escape']] },
    { label: 'Print Screen', keys: [['PrintScreen', 'PrintScreen']] },
  ];

  async function openPaste() {
    keysOpen = false;
    pasteText = '';
    pasteOpen = true;
    try {
      pasteText = (await navigator.clipboard?.readText()) ?? '';
    } catch {
      // Clipboard access was refused; the operator can type or paste.
    }
  }

  function sendText() {
    if (pasteText) session?.sendControl({ type: 'text', text: pasteText });
    pasteOpen = false;
    // The dialog returns focus to its opener as it closes; take it back after.
    setTimeout(() => canvas?.focus({ preventScroll: true }), 0);
  }

  // ---- fullscreen ----

  async function toggleFullscreen() {
    if (!root) return;
    if (document.fullscreenElement) {
      await document.exitFullscreen();
      return;
    }
    await root.requestFullscreen();
    // Chromium can capture Escape and system shortcuts in fullscreen.
    const keyboard = (navigator as Navigator & { keyboard?: { lock?: (keys?: string[]) => Promise<void> } }).keyboard;
    keyboard?.lock?.().catch(() => undefined);
    canvas?.focus({ preventScroll: true });
  }

  onMount(() => {
    ctx = canvas!.getContext('2d', { alpha: false, desynchronized: true });
    const onFullscreen = () => (fullscreen = document.fullscreenElement === root);
    const onBlur = () => releaseAll();
    document.addEventListener('fullscreenchange', onFullscreen);
    window.addEventListener('blur', onBlur);
    // Wheel listeners must be non-passive to stop the page from scrolling.
    canvas!.addEventListener('wheel', onWheel, { passive: false });
    const timer = window.setInterval(() => {
      stats = { fps: frames, kbps: Math.round((bytes * 8) / 1000) };
      frames = 0;
      bytes = 0;
    }, 1000);
    connect();
    return () => {
      clearInterval(timer);
      cancelAnimationFrame(moveFrame);
      document.removeEventListener('fullscreenchange', onFullscreen);
      window.removeEventListener('blur', onBlur);
      canvas?.removeEventListener('wheel', onWheel);
      session?.close();
      session = null;
    };
  });

  const status = $derived(phase === 'connecting' ? 'Connecting…' : phase === 'connected' ? 'Live' : endMessage || 'Ended');
  const bandwidth = $derived(stats.kbps >= 1000 ? `${(stats.kbps / 1000).toFixed(1)} Mbit/s` : `${stats.kbps} kbit/s`);
</script>

<div class={['desktop', { fullscreen }]} bind:this={root}>
  <div class="bar">
    <span class={['state', phase]}>{status}</span>
    {#if phase === 'connected'}
      <span class="meta mono" title="Frames drawn and data received in the last second">
        {frameWidth}×{frameHeight} · {stats.fps} fps · {bandwidth}
      </span>
    {/if}
    <div class="spacer"></div>

    {#if displays.length > 1}
      <select
        class="input sm"
        aria-label="Display"
        value={displayId}
        onchange={(e) => {
          displayId = Number(e.currentTarget.value);
          applySettings({ display: displayId });
        }}
      >
        {#each displays as d (d.id)}
          <option value={d.id}>{d.name || `Display ${d.id}`}{d.primary ? ' (main)' : ''}</option>
        {/each}
      </select>
    {/if}
    <select
      class="input sm"
      aria-label="Image quality"
      title="Image quality"
      value={quality}
      onchange={(e) => {
        quality = Number(e.currentTarget.value);
        applySettings({ quality });
      }}
    >
      {#each qualities as q (q.value)}
        <option value={q.value}>{q.label}</option>
      {/each}
    </select>
    <select
      class="input sm"
      aria-label="Resolution"
      title="Resolution sent by the agent"
      value={scale}
      onchange={(e) => {
        scale = e.currentTarget.value as Scale;
        applySettings({ scale });
      }}
    >
      <option value="auto">Auto resolution</option>
      <option value="full">Full resolution</option>
      <option value="half">Half resolution</option>
    </select>
    <select
      class="input sm"
      aria-label="Frame rate limit"
      title="Frame rate limit"
      value={fps}
      onchange={(e) => {
        fps = Number(e.currentTarget.value);
        applySettings({ fps });
      }}
    >
      {#each [10, 15, 30, 60] as rate (rate)}
        <option value={rate}>{rate} fps</option>
      {/each}
    </select>

    <div class="group">
      <button
        class={['btn ghost sm icon', { on: control }]}
        title={control ? 'Controlling: click for view only' : 'View only: click to take control'}
        aria-pressed={control}
        onclick={() => {
          if (control) releaseAll();
          control = !control;
        }}
      >
        <Icon name="pointer" size={15} />
      </button>
      <div class="keys">
        <button class="btn ghost sm icon" title="Send keys" aria-expanded={keysOpen} disabled={!session} onclick={() => (keysOpen = !keysOpen)}>
          <Icon name="keyboard" size={15} />
        </button>
        {#if keysOpen}
          <div class="menu" role="menu">
            {#each combos as combo (combo.label)}
              <button role="menuitem" onclick={() => sendCombo(combo.keys)}>{combo.label}</button>
            {/each}
            <hr />
            <button role="menuitem" onclick={openPaste}><Icon name="clipboard" size={13} /> Type text…</button>
          </div>
        {/if}
      </div>
      <button class={['btn ghost sm icon', { on: !fit }]} title={fit ? 'Fit to window: click for actual size' : 'Actual size: click to fit'} onclick={() => (fit = !fit)}>
        <Icon name={fit ? 'minimize' : 'maximize'} size={15} />
      </button>
      <button class="btn ghost sm icon" title="Redraw the whole screen" disabled={!session} onclick={() => session?.sendControl({ type: 'refresh' })}>
        <Icon name="refresh" size={15} />
      </button>
      <button class="btn ghost sm icon" title={fullscreen ? 'Exit full screen (Shift+Esc)' : 'Full screen'} onclick={toggleFullscreen}>
        <Icon name={fullscreen ? 'minimize' : 'monitor'} size={15} />
      </button>
    </div>
    {#if phase === 'ended'}
      <button class="btn sm primary" onclick={connect}><Icon name="rerun" size={13} /> Reconnect</button>
    {:else}
      <button class="btn sm" onclick={disconnect}><Icon name="x" size={13} /> Disconnect</button>
    {/if}
  </div>

  {#if notice}
    <div class="notice"><Icon name="alert" size={14} /> {notice} <button class="btn ghost sm icon" aria-label="Dismiss" onclick={() => (notice = '')}><Icon name="x" size={12} /></button></div>
  {/if}

  <div class={['viewport', { fit }]} bind:this={viewport} bind:clientWidth={viewportWidth} bind:clientHeight={viewportHeight}>
    <canvas
      bind:this={canvas}
      class={{ control, focused }}
      style:width="{shown.width}px"
      style:height="{shown.height}px"
      tabindex="0"
      aria-label="Remote screen of {agentId}"
      onpointerdown={onPointer}
      onpointermove={onPointer}
      onpointerup={onPointer}
      oncontextmenu={(e) => control && e.preventDefault()}
      onkeydown={onKey}
      onkeyup={onKey}
      onfocus={() => (focused = true)}
      onblur={() => {
        focused = false;
        releaseAll();
      }}
    ></canvas>

    {#if phase !== 'connected'}
      <div class="overlay">
        {#if phase === 'connecting'}
          <div class="spinner"></div>
          <p>Starting screen capture…</p>
        {:else}
          <Icon name="monitor" size={30} />
          <p>{endMessage || 'The session ended.'}</p>
          <button class="btn primary" onclick={connect}><Icon name="rerun" size={14} /> Reconnect</button>
        {/if}
      </div>
    {/if}
  </div>

  <div class="hint">
    {#if !control}
      View only: your mouse and keyboard are not sent.
    {:else if focused}
      Keyboard goes to the remote screen{fullscreen ? ' · Shift+Esc leaves full screen' : ''}. Click outside to release it.
    {:else}
      Click the screen to control it. Disconnecting stops the capture.
    {/if}
  </div>
</div>

<Modal bind:open={pasteOpen} title="Type text on the remote screen">
  <p class="small muted">The text is typed key by key into the focused window, so it works anywhere, including login prompts.</p>
  <textarea class="input paste" bind:value={pasteText} rows="6" spellcheck="false" placeholder="Text to type"></textarea>
  {#snippet footer()}
    <button class="btn ghost" onclick={() => (pasteOpen = false)}>Cancel</button>
    <button class="btn primary" disabled={!pasteText} onclick={sendText}>Type it</button>
  {/snippet}
</Modal>

<style>
  .desktop {
    display: flex;
    flex-direction: column;
    height: 100%;
    min-height: 420px;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: #05070b;
    overflow: hidden;
  }
  .desktop.fullscreen {
    min-height: 0;
    border: none;
    border-radius: 0;
  }
  .bar {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
    padding: 6px 8px 6px 12px;
    background: var(--surface);
    border-bottom: 1px solid var(--border);
    font-size: 12.5px;
  }
  .spacer {
    flex: 1;
  }
  .group {
    display: flex;
    gap: 2px;
    padding: 0 4px;
  }
  .state {
    font-weight: 600;
  }
  .state.connecting {
    color: var(--warning);
  }
  .state.connected {
    color: var(--success);
  }
  .state.ended {
    color: var(--muted);
    font-weight: 500;
  }
  .meta {
    color: var(--muted);
    font-size: 11.5px;
  }
  select.input.sm {
    height: 28px;
    padding: 0 6px;
    font-size: 12px;
    width: auto;
  }
  .btn.on {
    color: var(--accent);
    background: var(--accent-soft);
  }
  .keys {
    position: relative;
  }
  .menu {
    position: absolute;
    right: 0;
    top: calc(100% + 6px);
    z-index: 30;
    width: 210px;
    padding: 5px;
    background: var(--surface);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius);
    box-shadow: var(--shadow);
  }
  .menu button {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    padding: 7px 9px;
    border: none;
    border-radius: 6px;
    background: none;
    color: var(--text);
    font: inherit;
    font-size: 12.5px;
    text-align: left;
    cursor: pointer;
  }
  .menu button:hover {
    background: var(--accent-soft);
  }
  .menu hr {
    border: none;
    border-top: 1px solid var(--border);
    margin: 4px 2px;
  }
  .notice {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 12px;
    background: var(--warning-soft);
    color: var(--text);
    font-size: 12.5px;
  }
  .viewport {
    position: relative;
    flex: 1;
    min-height: 0;
    overflow: auto;
    display: grid;
  }
  .viewport.fit {
    overflow: hidden;
    place-items: center;
  }
  canvas {
    display: block;
    margin: auto;
    outline: none;
    image-rendering: auto;
    background: #000;
    touch-action: none;
  }
  canvas.control {
    /* The remote pointer is part of the picture; a small dot marks the local one. */
    cursor:
      url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='10' height='10'%3E%3Ccircle cx='5' cy='5' r='3' fill='white' stroke='black' stroke-width='1.2'/%3E%3C/svg%3E")
        5 5,
      crosshair;
  }
  canvas.focused {
    box-shadow: 0 0 0 1px var(--accent);
  }
  .overlay {
    position: absolute;
    inset: 0;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 10px;
    color: #c9d1e0;
    background: rgba(5, 7, 11, 0.82);
    text-align: center;
    padding: 20px;
  }
  .overlay p {
    margin: 0;
    max-width: 520px;
  }
  .spinner {
    width: 26px;
    height: 26px;
    border-radius: 50%;
    border: 2px solid rgba(255, 255, 255, 0.15);
    border-top-color: var(--accent);
    animation: spin 0.8s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(360deg);
    }
  }
  .hint {
    padding: 5px 12px;
    font-size: 11.5px;
    color: var(--muted);
    background: var(--surface);
    border-top: 1px solid var(--border);
  }
  .paste {
    width: 100%;
    margin-top: 8px;
    font-family: var(--font-mono);
    resize: vertical;
  }
  @media (max-width: 900px) {
    select.input.sm {
      font-size: 16px;
      max-width: 100%;
    }
    .bar, .group {
      gap: 2px;
      padding: 4px;
    }
    .group {
      flex-wrap: wrap;
    }
  }
</style>
