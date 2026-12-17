<script lang="ts">
  import { tick, untrack } from 'svelte';
  import { readEventStream, StreamError } from '../lib/sse';
  import { auth } from '../lib/session.svelte';
  import { bytes, copyText, stripAnsi } from '../lib/format';
  import { toast } from '../lib/toast.svelte';
  import type { CommandTarget, OutputChunk } from '../lib/types';
  import Icon from './Icon.svelte';

  let {
    target,
    onstatus,
  }: { target: CommandTarget; onstatus?: (target: CommandTarget) => void } = $props();

  type StreamState = 'connecting' | 'live' | 'ended' | 'reconnecting' | 'error';
  const MAX_RENDER_BYTES = 2 * 1024 * 1024;

  let chunks = $state<OutputChunk[]>([]);
  let streamState = $state<StreamState>('connecting');
  let errorMessage = $state('');
  let filter = $state<'all' | 'stdout' | 'stderr'>('all');
  let wrap = $state(true);
  let follow = $state(true);
  let viewport: HTMLDivElement | undefined = $state();

  // Merge consecutive chunks of the same stream to keep the DOM small.
  const view = $derived.by(() => {
    const visible = filter === 'all' ? chunks : chunks.filter((c) => c.stream === filter);
    let total = 0;
    for (const c of visible) total += c.data.length;
    let skip = total - MAX_RENDER_BYTES;
    const segments: { stream: string; text: string }[] = [];
    for (const c of visible) {
      let text = c.data;
      if (skip > 0) {
        if (text.length <= skip) {
          skip -= text.length;
          continue;
        }
        text = text.slice(skip);
        skip = 0;
      }
      const last = segments[segments.length - 1];
      if (last && last.stream === c.stream) last.text += text;
      else segments.push({ stream: c.stream, text });
    }
    for (const s of segments) s.text = stripAnsi(s.text);
    return { segments, total, truncated: total > MAX_RENDER_BYTES };
  });

  const stderrCount = $derived(chunks.filter((c) => c.stream === 'stderr').length);

  $effect(() => {
    const targetId = target.id;
    const controller = new AbortController();
    // Only the target id is a dependency; the stream loop reads chunks.
    untrack(() => {
      chunks = [];
      streamState = 'connecting';
      errorMessage = '';
      void stream(targetId, controller);
    });
    return () => controller.abort();
  });

  function insert(incoming: OutputChunk[]) {
    if (incoming.length === 0) return;
    const known = new Set(chunks.map((c) => c.seq));
    const fresh = incoming.filter((c) => !known.has(c.seq));
    if (fresh.length === 0) return;
    const lastSeq = chunks.length ? chunks[chunks.length - 1].seq : -1;
    if (fresh.every((c) => c.seq > lastSeq)) {
      fresh.sort((a, b) => a.seq - b.seq);
      chunks.push(...fresh);
    } else {
      chunks = [...chunks, ...fresh].sort((a, b) => a.seq - b.seq);
    }
    void scrollToEnd();
  }

  async function stream(targetId: string, controller: AbortController) {
    let attempt = 0;
    while (!controller.signal.aborted) {
      let ended = false;
      try {
        const maxSeq = chunks.length ? chunks[chunks.length - 1].seq : 0;
        const fromSeq = Math.max(0, maxSeq - 256);
        await readEventStream(
          `/api/v1/targets/${encodeURIComponent(targetId)}/output/stream?from_seq=${fromSeq}`,
          auth.token,
          (message) => {
            if (message.event === 'chunks') {
              streamState = 'live';
              attempt = 0;
              insert(JSON.parse(message.data) as OutputChunk[]);
            } else if (message.event === 'status') {
              if (streamState !== 'ended') streamState = 'live';
              onstatus?.(JSON.parse(message.data) as CommandTarget);
            } else if (message.event === 'end') {
              ended = true;
              streamState = 'ended';
              onstatus?.(JSON.parse(message.data) as CommandTarget);
            }
          },
          controller.signal,
        );
      } catch (err) {
        if (controller.signal.aborted) return;
        if (err instanceof StreamError && (err.status === 404 || err.status === 401 || err.status === 403)) {
          streamState = 'error';
          errorMessage = err.message;
          return;
        }
      }
      if (ended || controller.signal.aborted) return;
      streamState = 'reconnecting';
      attempt++;
      await new Promise((resolve) => setTimeout(resolve, Math.min(10000, 400 * 2 ** Math.min(attempt, 5))));
    }
  }

  async function scrollToEnd() {
    if (!follow) return;
    await tick();
    if (viewport) viewport.scrollTop = viewport.scrollHeight;
  }

  function onScroll() {
    if (!viewport) return;
    const atBottom = viewport.scrollHeight - viewport.scrollTop - viewport.clientHeight < 24;
    if (follow !== atBottom) follow = atBottom;
  }

  function fullText(): string {
    const visible = filter === 'all' ? chunks : chunks.filter((c) => c.stream === filter);
    return stripAnsi(visible.map((c) => c.data).join(''));
  }

  async function copyAll() {
    toast((await copyText(fullText())) ? 'Output copied to clipboard' : 'Copy failed', 'info', 2000);
  }

  function download() {
    const blob = new Blob([fullText()], { type: 'text/plain;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `${target.agent_id}-${target.id.slice(0, 8)}${filter === 'all' ? '' : `-${filter}`}.log`;
    a.click();
    URL.revokeObjectURL(url);
  }
</script>

<div class="terminal">
  <div class="bar">
    <div class="segmented" role="tablist" aria-label="Output stream">
      <button class:active={filter === 'all'} onclick={() => (filter = 'all')}>All</button>
      <button class:active={filter === 'stdout'} onclick={() => (filter = 'stdout')}>stdout</button>
      <button class:active={filter === 'stderr'} onclick={() => (filter = 'stderr')}>
        stderr {#if stderrCount > 0}<span class="count">{stderrCount}</span>{/if}
      </button>
    </div>
    <span class={['state', streamState]}>
      {#if streamState === 'live'}Streaming
      {:else if streamState === 'connecting'}Connecting…
      {:else if streamState === 'reconnecting'}Reconnecting…
      {:else if streamState === 'ended'}Complete
      {:else}Unavailable{/if}
    </span>
    <span class="spacer"></span>
    <span class="muted small">{bytes(view.total)}</span>
    <button class={['btn sm ghost icon', { on: wrap }]} title="Wrap lines" aria-pressed={wrap} onclick={() => (wrap = !wrap)}>
      <Icon name="wrap" size={14} />
    </button>
    <button
      class={['btn sm ghost icon', { on: follow }]}
      title="Follow output"
      aria-pressed={follow}
      onclick={() => {
        follow = !follow;
        void scrollToEnd();
      }}
    >
      <Icon name="follow" size={14} />
    </button>
    <button class="btn sm ghost icon" title="Copy output" onclick={copyAll} disabled={chunks.length === 0}>
      <Icon name="copy" size={14} />
    </button>
    <button class="btn sm ghost icon" title="Download output" onclick={download} disabled={chunks.length === 0}>
      <Icon name="download" size={14} />
    </button>
  </div>

  <div class="viewport" bind:this={viewport} onscroll={onScroll}>
    {#if view.truncated}
      <div class="notice">Showing the last {bytes(MAX_RENDER_BYTES)} — download for the full output.</div>
    {/if}
    {#if streamState === 'error'}
      <div class="placeholder">{errorMessage}</div>
    {:else if view.segments.length === 0}
      <div class="placeholder">
        {#if streamState === 'ended'}
          No {filter === 'all' ? '' : filter + ' '}output.
        {:else if target.status === 'pending'}
          Waiting for the agent to pick up this job…
        {:else}
          Waiting for output…
        {/if}
      </div>
    {:else}
      <pre class:wrap>{#each view.segments as segment, i (i)}<span class={segment.stream}>{segment.text}</span>{/each}</pre>
    {/if}
  </div>
</div>

<style>
  .terminal {
    display: flex;
    flex-direction: column;
    min-height: 0;
    flex: 1;
    border-radius: var(--radius);
    overflow: hidden;
    border: 1px solid var(--border);
    background: var(--terminal-bg);
  }
  .bar {
    flex-wrap: wrap;
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 8px 10px;
    border-bottom: 1px solid var(--border);
    background: var(--surface);
  }
  .bar .btn.on {
    color: var(--accent);
    background: var(--accent-soft);
  }
  .state {
    margin-left: 8px;
    font-size: 12px;
    color: var(--muted);
  }
  .state.live {
    color: var(--info);
  }
  .state.ended {
    color: var(--text-2);
  }
  .state.reconnecting,
  .state.error {
    color: var(--warning);
  }
  .viewport {
    flex: 1;
    min-height: 260px;
    max-height: 62vh;
    overflow: auto;
    padding: 14px 16px;
  }
  pre {
    margin: 0;
    color: var(--terminal-text);
    font-size: 12.5px;
    line-height: 1.6;
    white-space: pre;
    tab-size: 4;
  }
  pre.wrap {
    white-space: pre-wrap;
    word-break: break-word;
  }
  .stderr {
    color: var(--terminal-err);
  }
  .placeholder {
    color: #6b7487;
    font-family: var(--font-mono);
    font-size: 12.5px;
  }
  .notice {
    margin-bottom: 10px;
    font-size: 12px;
    color: var(--warning);
  }
</style>
