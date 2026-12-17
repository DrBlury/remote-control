<script lang="ts">
  import { untrack } from 'svelte';
  import { api } from '../lib/api';
  import { debounce, subscribe } from '../lib/live.svelte';
  import { clock } from '../lib/now.svelte';
  import { can } from '../lib/session.svelte';
  import { setDraft } from '../lib/draft.svelte';
  import { navigate } from '../lib/router.svelte';
  import { relativeTime } from '../lib/format';
  import type { Agent, AgentStatus } from '../lib/types';
  import Icon from '../components/Icon.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import Labels from '../components/Labels.svelte';
  import Empty from '../components/Empty.svelte';
  import ErrorBanner from '../components/ErrorBanner.svelte';

  let { params: _params }: { params: Record<string, string> } = $props();

  let agents = $state<Agent[] | null>(null);
  let error = $state('');
  let search = $state('');
  let statusFilter = $state<'all' | AgentStatus>('all');
  let selected = $state<Set<string>>(new Set());

  async function load() {
    try {
      agents = await api.agents();
      error = '';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load agents';
    }
  }

  $effect(() => {
    untrack(load);
    const refresh = debounce(load, 300);
    const timer = setInterval(load, 20000);
    const unsubscribe = subscribe((event) => {
      if (event.type === 'agent' || event.type === 'resync') refresh();
    });
    return () => {
      unsubscribe();
      clearInterval(timer);
    };
  });

  const counts = $derived.by(() => {
    const c = { all: 0, online: 0, stale: 0, offline: 0 };
    for (const a of agents ?? []) {
      c.all++;
      c[a.status]++;
    }
    return c;
  });

  const filtered = $derived.by(() => {
    const q = search.trim().toLowerCase();
    return (agents ?? []).filter((a) => {
      if (statusFilter !== 'all' && a.status !== statusFilter) return false;
      if (!q) return true;
      const haystack = [a.id, a.hostname, a.os, a.arch, a.version, ...Object.entries(a.labels).map(([k, v]) => `${k}=${v}`)]
        .join(' ')
        .toLowerCase();
      return q.split(/\s+/).every((term) => haystack.includes(term));
    });
  });

  const allFilteredSelected = $derived(filtered.length > 0 && filtered.every((a) => selected.has(a.id)));
  const someFilteredSelected = $derived(filtered.some((a) => selected.has(a.id)));

  function toggle(id: string) {
    const next = new Set(selected);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    selected = next;
  }

  function toggleAll() {
    const next = new Set(selected);
    if (allFilteredSelected) filtered.forEach((a) => next.delete(a.id));
    else filtered.forEach((a) => next.add(a.id));
    selected = next;
  }

  function runOnSelected() {
    setDraft([...selected]);
    navigate('/run');
  }
</script>

<div class="page">
  <div class="page-header">
    <div>
      <h1>Agents</h1>
      <div class="subtitle">{#if agents}{counts.all} registered, {counts.online} online{:else}Loading fleet…{/if}</div>
    </div>
    {#if can('run_commands')}
      <button class="btn primary" disabled={selected.size === 0} onclick={runOnSelected}>
        <Icon name="play" size={14} /> Run on {selected.size} selected
      </button>
    {/if}
  </div>

  {#if error}<ErrorBanner message={error} onretry={load} />{/if}

  <div class="card">
    <div class="card-header toolbar">
      <div class="search">
        <Icon name="search" size={15} />
        <input class="input" type="search" aria-label="Search agents" placeholder="Search agents" bind:value={search} />
      </div>
      <div class="segmented">
        {#each ['all', 'online', 'stale', 'offline'] as const as s (s)}
          <button class:active={statusFilter === s} aria-pressed={statusFilter === s} onclick={() => (statusFilter = s)}>
            {s === 'all' ? 'All' : s[0].toUpperCase() + s.slice(1)} <span class="count">{counts[s]}</span>
          </button>
        {/each}
      </div>
    </div>

    {#if agents === null}
      <div class="card-body"><div class="skeleton" style="height: 180px"></div></div>
    {:else if agents.length === 0}
      <Empty icon="plug" title="No agents have connected yet">
        Start an agent with <code>CONTROL_PLANE_ADDR</code> and its mTLS certificate; it registers itself on first connect.
      </Empty>
    {:else if filtered.length === 0}
      <Empty icon="search" title="No agents match your filters" />
    {:else}
      <div class="table-wrap">
        <table class="table">
          <thead>
            <tr>
              {#if can('run_commands')}
                <th class="shrink selection">
                  <label>
                    <input
                      class="checkbox"
                      type="checkbox"
                      aria-label="Select all"
                      checked={allFilteredSelected}
                      indeterminate={!allFilteredSelected && someFilteredSelected}
                      onchange={toggleAll}
                    />
                    <span>Select all</span>
                  </label>
                </th>
              {/if}
              <th>Agent</th>
              <th>Status</th>
              <th>Platform</th>
              <th>Version</th>
              <th>Labels</th>
              <th class="shrink">Last seen</th>
            </tr>
          </thead>
          <tbody>
            {#each filtered as agent (agent.id)}
              <tr
                class={['clickable', { selected: selected.has(agent.id) }]}
                onclick={() => navigate(`/agents/${encodeURIComponent(agent.id)}`)}
              >
                {#if can('run_commands')}
                  <td class="shrink selection" onclick={(e) => e.stopPropagation()}>
                    <label>
                      <input
                        class="checkbox"
                        type="checkbox"
                        aria-label="Select {agent.id}"
                        checked={selected.has(agent.id)}
                        onchange={() => toggle(agent.id)}
                      />
                    </label>
                  </td>
                {/if}
                <td class="identity">
                  <div class="agent">
                    <span class="aid">{agent.id}</span>
                    <span class="muted small">{agent.hostname}</span>
                  </div>
                </td>
                <td class="presence">
                  <span class="status">
                    <StatusBadge status={agent.status} size="sm" />
                    {#if !agent.identity_bound}<span class="chip warn" title="Certificate binding was reset">unbound</span>{/if}
                  </span>
                </td>
                <td class="platform mono small">{agent.os}/{agent.arch}</td>
                <td class="version mono small">{agent.version}</td>
                <td class="tags"><Labels labels={agent.labels} /></td>
                <td class="seen shrink muted small" title={agent.last_seen_at ?? ''}>
                  {agent.status === 'online' ? 'now' : relativeTime(agent.last_seen_at, clock.now)}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </div>
</div>

<style>
  .search {
    position: relative;
    flex: 1;
    min-width: min(100%, 260px);
    max-width: 460px;
    color: var(--muted);
  }
  .search :global(.icon) {
    position: absolute;
    left: 11px;
    top: 50%;
    transform: translateY(-50%);
  }
  .search .input {
    padding-left: 34px;
  }
  .card-header.toolbar {
    justify-content: space-between;
  }
  .agent {
    white-space: nowrap;
    display: flex;
    flex-direction: column;
  }
  .aid {
    font-weight: 600;
  }
  .status {
    display: inline-flex;
    align-items: center;
    gap: 8px;
  }
  .chip.warn {
    background: var(--warning-soft);
    color: var(--warning);
  }
  code {
    font-size: 12px;
  }
  .selection label {
    display: flex;
    align-items: center;
    cursor: pointer;
  }
  .selection label span {
    display: none;
  }
  @container (max-width: 850px) {
    thead tr, th.selection {
      display: block;
    }
    th.selection {
      position: static;
      padding: 0 14px;
      width: auto;
      text-transform: none;
      letter-spacing: normal;
      font-size: 13px;
    }
    .selection label {
      min-height: 44px;
      gap: 12px;
    }
    .selection label span {
      display: inline;
    }
    tbody tr {
      grid-template-columns: minmax(0, 1fr) auto;
      grid-template-areas: 'identity presence' 'platform version' 'tags seen';
    }
    tbody tr:has(.selection) {
      grid-template-columns: 20px minmax(0, 1fr) auto;
      grid-template-areas: 'check identity presence' '. platform version' '. tags seen';
    }
    .selection {
      grid-area: check;
    }
    td.selection label {
      margin: 0 -12px;
      justify-content: center;
    }
    .identity { grid-area: identity; }
    .presence { grid-area: presence; }
    .platform { grid-area: platform; }
    .version { grid-area: version; }
    .tags { grid-area: tags; }
    .seen { grid-area: seen; }
    .presence, .version, .seen {
      text-align: right;
    }
    .agent {
      white-space: normal;
    }
    .status {
      flex-direction: column;
      align-items: end;
      gap: 4px;
    }
  }
  @container (min-width: 580px) and (max-width: 850px) {
    tbody tr {
      grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto auto;
      grid-template-areas: 'identity platform version presence' 'identity tags tags seen';
    }
    tbody tr:has(.selection) {
      grid-template-columns: 20px minmax(0, 1fr) minmax(0, 1fr) auto auto;
      grid-template-areas: 'check identity platform version presence' 'check identity tags tags seen';
    }
  }
  @media (max-width: 680px) {
    .search, .segmented {
      max-width: none;
      width: 100%;
      flex: auto;
    }
    .segmented button {
      flex: 1;
      padding: 0 2px;
      gap: 4px;
      justify-content: center;
    }
    .segmented .count {
      display: none;
    }
  }
</style>
