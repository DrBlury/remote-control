<script lang="ts">
  import { onMount } from 'svelte';
  import { Terminal } from '@xterm/xterm';
  import { FitAddon } from '@xterm/addon-fit';
  import { WebglAddon } from '@xterm/addon-webgl';
  import { WebLinksAddon } from '@xterm/addon-web-links';
  import { Unicode11Addon } from '@xterm/addon-unicode11';
  import '@xterm/xterm/css/xterm.css';
  import { openSession, type RemoteSession, type SessionEndInfo } from '../lib/remote-session';
  import Icon from './Icon.svelte';

  let { agentId }: { agentId: string } = $props();

  type State = 'connecting' | 'connected' | 'ended';
  const FONT_KEY = 'rc.terminal.fontSize';

  let phase = $state<State>('connecting');
  let endMessage = $state('');
  let fontSize = $state(Number(localStorage.getItem(FONT_KEY)) || 13);
  let fullscreen = $state(false);
  let host: HTMLDivElement | undefined = $state();

  let term: Terminal | undefined;
  let fit: FitAddon | undefined;
  let session: RemoteSession | null = null;
  let fitFrame = 0;

  const theme = {
    background: '#070a10',
    foreground: '#d7dce8',
    cursor: '#ff805c',
    cursorAccent: '#070a10',
    selectionBackground: 'rgba(255, 128, 92, 0.3)',
    black: '#1b2230',
    red: '#f87171',
    green: '#34d399',
    yellow: '#fbbf24',
    blue: '#6b8afd',
    magenta: '#c084fc',
    cyan: '#22d3ee',
    white: '#d7dce8',
    brightBlack: '#4b5568',
    brightRed: '#fca5a5',
    brightGreen: '#6ee7b7',
    brightYellow: '#fde68a',
    brightBlue: '#a5b4fc',
    brightMagenta: '#d8b4fe',
    brightCyan: '#67e8f9',
    brightWhite: '#ffffff',
  };

  function fitSoon() {
    cancelAnimationFrame(fitFrame);
    fitFrame = requestAnimationFrame(() => {
      try {
        fit?.fit();
      } catch {
        // The terminal is hidden or detached.
      }
    });
  }

  function describe(info: SessionEndInfo): string {
    if (info.reason === 'exited') return `Shell exited${info.exitCode !== undefined ? ` with code ${info.exitCode}` : ''}`;
    return info.error ?? 'Session closed';
  }

  async function connect() {
    if (!term) return;
    session?.close();
    session = null;
    phase = 'connecting';
    endMessage = '';
    term.reset();
    try {
      const current = await openSession(agentId, 'terminal', { cols: term.cols, rows: term.rows }, {
        onReady: () => {
          phase = 'connected';
          // The PTY started with the size requested; re-send in case the
          // layout changed while connecting.
          current.sendControl({ type: 'resize', cols: term!.cols, rows: term!.rows });
          term?.focus();
        },
        onData: (data) => term?.write(data),
        onEnd: (info) => {
          if (session !== current) return;
          session = null;
          phase = 'ended';
          endMessage = describe(info);
          term?.write(`\r\n\x1b[2m[${endMessage}]\x1b[0m\r\n`);
        },
      });
      session = current;
    } catch (err) {
      phase = 'ended';
      endMessage = err instanceof Error ? err.message : 'Could not open a terminal';
    }
  }

  function disconnect() {
    session?.close();
    session = null;
    phase = 'ended';
    endMessage = 'Disconnected';
    term?.write(`\r\n\x1b[2m[Disconnected]\x1b[0m\r\n`);
  }

  function setFontSize(size: number) {
    fontSize = Math.min(24, Math.max(9, size));
    localStorage.setItem(FONT_KEY, String(fontSize));
    if (term) term.options.fontSize = fontSize;
    fitSoon();
  }

  function toggleFullscreen() {
    fullscreen = !fullscreen;
    fitSoon();
    term?.focus();
  }

  onMount(() => {
    const mono = getComputedStyle(document.documentElement).getPropertyValue('--font-mono').trim();
    term = new Terminal({
      fontFamily: mono || 'monospace',
      fontSize,
      lineHeight: 1.15,
      cursorBlink: true,
      scrollback: 10_000,
      allowProposedApi: true,
      macOptionIsMeta: true,
      theme,
    });
    fit = new FitAddon();
    term.loadAddon(fit);
    term.loadAddon(new WebLinksAddon());
    term.loadAddon(new Unicode11Addon());
    term.unicode.activeVersion = '11';
    term.open(host!);
    try {
      const webgl = new WebglAddon();
      webgl.onContextLoss(() => webgl.dispose());
      term.loadAddon(webgl);
    } catch {
      // Falls back to the DOM renderer.
    }
    fit.fit();

    term.onData((data) => session?.sendData(data));
    term.onBinary((data) => session?.sendData(Uint8Array.from(data, (c) => c.charCodeAt(0))));
    term.onResize(({ cols, rows }) => session?.sendControl({ type: 'resize', cols, rows }));

    const observer = new ResizeObserver(fitSoon);
    observer.observe(host!);
    connect();

    return () => {
      observer.disconnect();
      cancelAnimationFrame(fitFrame);
      session?.close();
      term?.dispose();
    };
  });

  const stateLabel = $derived(
    phase === 'connecting' ? 'Connecting…' : phase === 'connected' ? 'Connected' : endMessage || 'Ended',
  );
</script>

<svelte:window
  onkeydown={(event) => {
    if (fullscreen && event.key === 'Escape' && event.shiftKey) toggleFullscreen();
  }}
/>

<div class={['terminal-panel', { fullscreen }]}>
  <div class="bar">
    <span class={['state', phase]}>{stateLabel}</span>
    <span class="hint small muted">Closing this view ends the shell</span>
    <div class="spacer"></div>
    <div class="group" role="group" aria-label="Font size">
      <button class="btn ghost sm icon" title="Smaller text" onclick={() => setFontSize(fontSize - 1)}><Icon name="minus" size={14} /></button>
      <span class="size mono">{fontSize}</span>
      <button class="btn ghost sm icon" title="Larger text" onclick={() => setFontSize(fontSize + 1)}><Icon name="plus" size={14} /></button>
    </div>
    {#if phase === 'connected'}
      <button class="btn sm" onclick={disconnect}><Icon name="x" size={13} /> Disconnect</button>
    {:else if phase === 'ended'}
      <button class="btn sm primary" onclick={connect}><Icon name="rerun" size={13} /> New session</button>
    {/if}
    <button class="btn ghost sm icon" title={fullscreen ? 'Exit full screen (Shift+Esc)' : 'Full screen'} onclick={toggleFullscreen}>
      <Icon name={fullscreen ? 'minimize' : 'maximize'} size={14} />
    </button>
  </div>
  <div class="screen" bind:this={host}></div>
</div>

<style>
  .terminal-panel {
    display: flex;
    flex-direction: column;
    min-height: 420px;
    height: 100%;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    overflow: hidden;
    background: #070a10;
  }
  .terminal-panel.fullscreen {
    position: fixed;
    min-height: 0;
    height: 100dvh;
    inset: 0;
    z-index: 50;
    border-radius: 0;
    border: none;
  }
  .bar {
    flex-wrap: wrap;
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 6px 8px 6px 12px;
    background: var(--surface);
    border-bottom: 1px solid var(--border);
  }
  .spacer {
    flex: 1;
  }
  .state {
    font-size: 12.5px;
    font-weight: 500;
  }
  .state.connecting {
    color: var(--warning);
  }
  .state.connected {
    color: var(--success);
  }
  .state.ended {
    color: var(--muted);
  }
  .hint {
    margin-left: 6px;
  }
  .group {
    display: inline-flex;
    align-items: center;
    gap: 2px;
  }
  .size {
    font-size: 12px;
    min-width: 20px;
    text-align: center;
    color: var(--muted);
  }
  .screen {
    flex: 1;
    min-height: 0;
    padding: 8px 4px 4px 10px;
  }
  .screen :global(.xterm) {
    height: 100%;
  }
  .screen :global(.xterm-viewport) {
    background: transparent !important;
  }
  @media (max-width: 700px) {
    .bar {
      gap: 4px;
      padding: 4px 8px;
    }
    .hint {
      display: none;
    }
  }
  @media (max-width: 430px) {
    .bar {
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
    }
    .state {
      padding-left: 6px;
      overflow-wrap: anywhere;
    }
    .spacer {
      display: none;
    }
    .group {
      grid-row: 2;
      justify-self: start;
    }
    .bar > button:last-child {
      grid-column: 2;
      grid-row: 1;
      justify-self: end;
    }
  }
</style>
