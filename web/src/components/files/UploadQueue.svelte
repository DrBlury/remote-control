<script lang="ts">
  import { bytes } from '../../lib/format';
  import {
    cancel,
    cancelAll,
    clearFinished,
    replace,
    replaceAll,
    retry,
    skipConflicts,
    uploads,
    type UploadItem,
  } from '../../lib/uploads.svelte';
  import Icon from '../Icon.svelte';

  const items = $derived(uploads.items);
  const counts = $derived({
    done: items.filter((i) => i.status === 'done').length,
    running: items.filter((i) => i.status === 'uploading' || i.status === 'queued').length,
    conflicts: items.filter((i) => i.status === 'conflict').length,
    failed: items.filter((i) => i.status === 'error').length,
  });
  const totals = $derived.by(() => {
    let size = 0;
    let sent = 0;
    for (const item of items) {
      if (item.status === 'cancelled') continue;
      size += item.size;
      sent += item.status === 'done' ? item.size : item.sent;
    }
    return { size, sent, percent: size > 0 ? Math.round((sent / size) * 100) : 100 };
  });

  function percent(item: UploadItem): number {
    if (item.status === 'done') return 100;
    return item.size > 0 ? Math.min(100, Math.round((item.sent / item.size) * 100)) : 0;
  }

  function speed(item: UploadItem): string {
    const elapsed = (performance.now() - item.startedAt) / 1000;
    if (item.status !== 'uploading' || elapsed < 0.5) return '';
    return `${bytes(item.sent / elapsed)}/s`;
  }

  let height = $state(0);
  $effect(() => {
    const root = document.documentElement.style;
    root.setProperty('--toast-offset', items.length > 0 && height > 0 ? `${height + 10}px` : '0px');
    return () => root.removeProperty('--toast-offset');
  });

  const statusText: Record<string, string> = {
    queued: 'Waiting',
    done: 'Uploaded',
    cancelled: 'Cancelled',
    conflict: 'Already exists',
  };
</script>

{#if items.length > 0}
  <section class="queue" aria-label="Uploads" bind:offsetHeight={height}>
    <header>
      <button class="title" onclick={() => (uploads.open = !uploads.open)} aria-expanded={uploads.open}>
        <Icon name={uploads.open ? 'chevronDown' : 'chevronRight'} size={14} />
        {#if counts.running > 0}
          Uploading {counts.running} {counts.running === 1 ? 'file' : 'files'} · {totals.percent}%
        {:else}
          Uploads · {counts.done} done{counts.failed ? `, ${counts.failed} failed` : ''}
        {/if}
      </button>
      {#if counts.running > 0}
        <button class="btn ghost sm" onclick={cancelAll}>Cancel all</button>
      {:else}
        <button class="btn ghost sm icon" title="Clear finished" onclick={clearFinished}><Icon name="x" size={14} /></button>
      {/if}
    </header>
    <div class="overall"><div class="fill" style:width="{totals.percent}%"></div></div>

    {#if uploads.open}
      {#if counts.conflicts > 0}
        <div class="conflicts">
          <span>{counts.conflicts} {counts.conflicts === 1 ? 'file already exists' : 'files already exist'}</span>
          <button class="btn sm" onclick={skipConflicts}>Skip</button>
          <button class="btn sm primary" onclick={replaceAll}>Replace</button>
        </div>
      {/if}
      <ul>
        {#each items as item (item.id)}
          <li class={item.status}>
            <div class="line">
              <span class="name truncate" title={item.target}>{item.name}</span>
              <span class="meta">
                {#if item.status === 'uploading'}
                  {bytes(item.sent)} / {bytes(item.size)} {speed(item)}
                {:else if item.status === 'error'}
                  <span class="err" title={item.error}>{item.error}</span>
                {:else}
                  {statusText[item.status]}
                {/if}
              </span>
              {#if item.status === 'conflict'}
                <button class="btn ghost sm" onclick={() => replace(item.id)}>Replace</button>
              {/if}
              {#if item.status === 'error'}
                <button class="btn ghost sm icon" title="Retry" onclick={() => retry(item.id)}><Icon name="rerun" size={13} /></button>
              {/if}
              {#if item.status === 'uploading' || item.status === 'queued' || item.status === 'conflict'}
                <button class="btn ghost sm icon" title="Cancel" onclick={() => cancel(item.id)}><Icon name="x" size={13} /></button>
              {:else if item.status === 'done'}
                <Icon name="check" size={14} />
              {/if}
            </div>
            {#if item.status === 'uploading'}
              <div class="bar"><div class="fill" style:width="{percent(item)}%"></div></div>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
  </section>
{/if}

<style>
  .queue {
    position: fixed;
    right: 20px;
    bottom: calc(20px + var(--nav-height, 0px));
    width: 380px;
    max-width: calc(100vw - 40px);
    background: var(--surface);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius);
    box-shadow: var(--shadow);
    z-index: 40;
    overflow: hidden;
  }
  header {
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 6px 6px 6px 10px;
  }
  .title {
    flex: 1;
    display: inline-flex;
    align-items: center;
    gap: 6px;
    background: none;
    border: none;
    color: var(--text);
    font: inherit;
    font-weight: 600;
    font-size: 13px;
    cursor: pointer;
    text-align: left;
    padding: 4px 0;
  }
  .overall {
    height: 2px;
    background: var(--border);
  }
  .overall .fill,
  .bar .fill {
    height: 100%;
    background: var(--accent);
    transition: width 0.2s ease;
  }
  .conflicts {
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 8px 10px;
    background: var(--warning-soft);
    font-size: 12.5px;
  }
  .conflicts span {
    flex: 1;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 4px 0;
    max-height: 280px;
    overflow-y: auto;
  }
  li {
    padding: 5px 10px;
  }
  .line {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 12.5px;
    min-height: 26px;
  }
  .name {
    flex: 1;
    min-width: 0;
  }
  .meta {
    color: var(--muted);
    font-size: 11.5px;
    white-space: nowrap;
    max-width: 170px;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .err {
    color: var(--danger);
  }
  li.done :global(svg) {
    color: var(--success);
  }
  li.cancelled .name {
    color: var(--muted);
    text-decoration: line-through;
  }
  .bar {
    height: 3px;
    margin-top: 4px;
    background: var(--border);
    border-radius: 2px;
    overflow: hidden;
  }
</style>
