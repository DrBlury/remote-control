<script lang="ts">
  import { untrack } from 'svelte';
  import { api } from '../lib/api';
  import { debounce, subscribe } from '../lib/live.svelte';
  import { clock } from '../lib/now.svelte';
  import { can } from '../lib/session.svelte';
  import { navigate, route } from '../lib/router.svelte';
  import { dateTime, duration, relativeTime } from '../lib/format';
  import type { Command, Page } from '../lib/types';
  import Icon from '../components/Icon.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import TargetBar from '../components/TargetBar.svelte';
  import Empty from '../components/Empty.svelte';
  import ErrorBanner from '../components/ErrorBanner.svelte';
  import Pagination from '../components/Pagination.svelte';

  let { params: _params }: { params: Record<string, string> } = $props();

  const PAGE_SIZE = 25;
  const statuses = [
    ['', 'All'],
    ['running', 'Running'],
    ['pending', 'Pending'],
    ['succeeded', 'Succeeded'],
    ['failed', 'Failed'],
    ['timed_out', 'Timed out'],
    ['cancelled', 'Cancelled'],
  ] as const;

  const status = $derived(route.query.get('status') ?? '');
  const agentFilter = $derived(route.query.get('agent') ?? '');
  const page = $derived(Math.max(0, Number(route.query.get('page') ?? '0') || 0));

  let result = $state<Page<Command> | null>(null);
  let error = $state('');
  let loading = $state(false);

  async function load() {
    loading = true;
    try {
      result = await api.commands({ page, page_size: PAGE_SIZE, status, agent_id: agentFilter });
      error = '';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load commands';
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    // Reload whenever the filters change.
    void status;
    void agentFilter;
    void page;
    untrack(load);
  });

  $effect(() => {
    const refresh = debounce(() => untrack(load), 400);
    return subscribe((event) => {
      if (event.type === 'command' || event.type === 'resync') refresh();
    });
  });

  function setQuery(next: Record<string, string>) {
    const query = new URLSearchParams(route.query);
    for (const [key, value] of Object.entries(next)) {
      if (value) query.set(key, value);
      else query.delete(key);
    }
    const qs = query.toString();
    navigate(`/commands${qs ? `?${qs}` : ''}`);
  }
</script>

<div class="page">
  <div class="page-header">
    <div>
      <h1>Commands</h1>
      <div class="subtitle">{#if result}{result.total} command{result.total === 1 ? '' : 's'}{status || agentFilter ? ' matching filters' : ' in history'}{:else}Loading history…{/if}</div>
    </div>
    {#if can('run_commands')}
      <a class="btn primary" href="#/run"><Icon name="play" size={14} /> Run command</a>
    {/if}
  </div>

  {#if error}<ErrorBanner message={error} onretry={load} />{/if}

  <div class="card">
    <div class="card-header toolbar">
      <select class="select status-filter" aria-label="Command status" value={status}
        onchange={(e) => setQuery({ status: e.currentTarget.value, page: '' })}>
        {#each statuses as [value, label] (value)}
          <option {value}>{value ? label : 'All statuses'}</option>
        {/each}
      </select>
      <div class="segmented">
        {#each statuses as [value, label] (value)}
          <button class:active={status === value} aria-pressed={status === value} onclick={() => setQuery({ status: value, page: '' })}>{label}</button>
        {/each}
      </div>
      <span class="spacer"></span>
      {#if agentFilter}
        <span class="chip">agent={agentFilter}
          <button class="clear" aria-label="Clear agent filter" onclick={() => setQuery({ agent: '', page: '' })}><Icon name="x" size={12} /></button>
        </span>
      {/if}
      <button class="btn sm ghost icon" title="Refresh" onclick={load} disabled={loading}><Icon name="refresh" size={14} /></button>
    </div>

    {#if result === null}
      <div class="card-body"><div class="skeleton" style="height: 220px"></div></div>
    {:else if result.items.length === 0}
      <Empty icon="terminal" title={status || agentFilter ? 'No commands match these filters' : 'No commands yet'}>
        {#if can('run_commands') && !status && !agentFilter}<a href="#/run">Run a command</a> on one or more agents.{/if}
      </Empty>
    {:else}
      <div class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              <th class="shrink">Status</th>
              <th>Command</th>
              <th>Targets</th>
              <th>Created by</th>
              <th class="shrink">Created</th>
              <th class="shrink">Duration</th>
            </tr>
          </thead>
          <tbody>
            {#each result.items as command (command.id)}
              {@const starts = command.targets.map((t) => t.started_at).filter(Boolean) as string[]}
              {@const ends = command.targets.map((t) => t.finished_at).filter(Boolean) as string[]}
              {@const active = command.status === 'running' || command.status === 'pending'}
              <tr class="clickable" onclick={() => navigate(`/commands/${command.id}`)}>
                <td class="shrink phase"><StatusBadge status={command.status} size="sm" /></td>
                <td class="cmd">
                  <div class="mono truncate" title={command.summary}>{command.summary}</div>
                  <div class="muted small mode">
                    {command.spec.shell ? 'shell' : 'exec'}{#if command.spec.timeout_seconds}{' · '}timeout {command.spec.timeout_seconds}s{/if}
                  </div>
                </td>
                <td class="targets">
                  <TargetBar counts={command.target_counts} total={command.targets.length} />
                  <div class="muted small truncate">
                    {command.targets.map((t) => t.agent_id).slice(0, 3).join(', ')}{command.targets.length > 3 ? ` +${command.targets.length - 3}` : ''}
                  </div>
                </td>
                <td class="small author">{command.created_by}</td>
                <td class="created shrink small muted" title={dateTime(command.created_at)}>{relativeTime(command.created_at, clock.now)}</td>
                <td class="elapsed shrink small">
                  {#if starts.length}
                    {duration(starts.sort()[0], active ? null : ends.sort().at(-1), clock.now)}
                  {:else}—{/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
      <Pagination page={result.page} pageSize={result.page_size} total={result.total} onchange={(p) => setQuery({ page: p ? String(p) : '' })} />
    {/if}
  </div>
</div>

<style>
  .cmd {
    max-width: 460px;
  }
  .cmd .mono {
    font-size: 13px;
  }
  .mode {
    margin-top: 2px;
  }
  .targets {
    width: 220px;
    max-width: 220px;
  }
  .targets .small {
    margin-top: 4px;
  }
  .chip .clear {
    border: none;
    background: none;
    color: inherit;
    cursor: pointer;
    padding: 0;
    display: inline-flex;
  }
  .status-filter {
    display: none;
  }
  @media (max-width: 900px) {
    .page-header .btn, .segmented, .toolbar .spacer {
      display: none;
    }
    .status-filter {
      display: block;
      width: auto;
      flex: 1;
    }
    .chip {
      order: 1;
    }
    .chip .clear {
      width: 44px;
      height: 44px;
      align-items: center;
      justify-content: center;
    }
  }
  @container (max-width: 850px) {
    tbody tr {
      grid-template-columns: minmax(0, 1fr) auto auto;
      grid-template-areas: 'cmd cmd phase' 'targets targets targets' 'author elapsed created';
    }
    .cmd {
      grid-area: cmd;
      max-width: none;
    }
    .cmd .mono {
      font-weight: 600;
    }
    .phase { grid-area: phase; }
    .targets {
      width: auto;
      grid-area: targets;
      max-width: none;
      margin: 4px 0;
    }
    .author { grid-area: author; }
    .created { grid-area: created; }
    .elapsed {
      grid-area: elapsed;
      color: var(--muted);
    }
    .created {
      text-align: right;
    }
    .author::before { content: 'By '; }
    .elapsed::before { content: 'Duration '; }
  }
  @container (min-width: 580px) and (max-width: 850px) {
    tbody tr {
      grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto;
      grid-template-areas: 'cmd targets phase' 'author elapsed created';
    }
  }
</style>
