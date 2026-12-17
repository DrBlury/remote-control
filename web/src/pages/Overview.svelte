<script lang="ts">
  import { untrack } from 'svelte';
  import { api } from '../lib/api';
  import { debounce, subscribe } from '../lib/live.svelte';
  import { clock } from '../lib/now.svelte';
  import { can } from '../lib/session.svelte';
  import { setDraft } from '../lib/draft.svelte';
  import { navigate } from '../lib/router.svelte';
  import { relativeTime } from '../lib/format';
  import type { Agent, Overview } from '../lib/types';
  import Icon from '../components/Icon.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import TargetBar from '../components/TargetBar.svelte';
  import Empty from '../components/Empty.svelte';
  import ErrorBanner from '../components/ErrorBanner.svelte';

  let { params: _params }: { params: Record<string, string> } = $props();

  let overview = $state<Overview | null>(null);
  let agents = $state<Agent[]>([]);
  let error = $state('');

  async function load() {
    try {
      const [o, a] = await Promise.all([api.overview(), api.agents()]);
      overview = o;
      agents = a;
      error = '';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load overview';
    }
  }

  $effect(() => {
    untrack(load);
    const refresh = debounce(load, 400);
    const timer = setInterval(load, 30000);
    const unsubscribe = subscribe(() => refresh());
    return () => {
      unsubscribe();
      clearInterval(timer);
    };
  });

  const successRate = $derived.by(() => {
    if (!overview) return null;
    const t = overview.targets;
    const finished = t.succeeded + t.failed + t.timed_out + t.cancelled;
    return finished === 0 ? null : Math.round((t.succeeded / finished) * 1000) / 10;
  });
  const onlineAgents = $derived(agents.filter((a) => a.status === 'online'));

  function runOnOnline() {
    setDraft(onlineAgents.map((a) => a.id));
    navigate('/run');
  }
</script>

<div class="page">
  <div class="page-header">
    <div>
      <h1>Overview</h1>
      {#if overview}
        <div class="subtitle">Updated {relativeTime(overview.server_time, clock.now)}</div>
      {/if}
    </div>
    {#if can('run_commands')}
      <button class="btn primary" disabled={onlineAgents.length === 0} onclick={runOnOnline}>
        <Icon name="play" size={14} /> Run on {onlineAgents.length} online agent{onlineAgents.length === 1 ? '' : 's'}
      </button>
    {/if}
  </div>

  {#if error}<ErrorBanner message={error} onretry={load} />{/if}

  <div class="card stats">
    <div class="stat">
      <div class="stat-head">Agents online</div>
      {#if overview}
        <div class="value">{overview.agents.online}<span class="of">/ {overview.agents.total}</span></div>
        <div class="meta">
          <span class:warn={overview.agents.stale > 0}>{overview.agents.stale} stale</span> · <span>{overview.agents.offline} offline</span>
        </div>
      {:else}<div class="skeleton sk"></div>{/if}
    </div>
    <div class="stat">
      <div class="stat-head">Running commands</div>
      {#if overview}
        <div class="value">{overview.commands.running}</div>
        <div class="meta">{overview.commands.pending} pending · {overview.commands.total} total</div>
      {:else}<div class="skeleton sk"></div>{/if}
    </div>
    <div class="stat">
      <div class="stat-head">Dispatch queue</div>
      {#if overview}
        <div class="value">{overview.queue_depth}</div>
        <div class="meta">waiting for an agent</div>
      {:else}<div class="skeleton sk"></div>{/if}
    </div>
    <div class="stat">
      <div class="stat-head">Success rate</div>
      {#if overview}
        <div class="value">{successRate === null ? '—' : `${successRate}%`}</div>
        <div class="meta">
          {overview.targets.succeeded} OK ·
          <span class:bad={overview.targets.failed + overview.targets.timed_out > 0}>{overview.targets.failed + overview.targets.timed_out} failed</span> ·
          {overview.targets.cancelled} cancelled
        </div>
      {:else}<div class="skeleton sk"></div>{/if}
    </div>
  </div>

  <div class="grid">
    <section class="card">
      <div class="card-header">
        <h2>Recent commands</h2>
        <a class="small" href="#/commands">View all</a>
      </div>
      {#if overview && overview.recent_commands.length === 0}
        <Empty icon="terminal" title="No commands yet">
          {#if can('run_commands')}<a href="#/run">Run your first command</a>{:else}Commands run by operators appear here.{/if}
        </Empty>
      {:else if overview}
        <ul class="list">
          {#each overview.recent_commands as command (command.id)}
            <li>
              <a class="item command" href="#/commands/{command.id}">
                <StatusBadge status={command.status} size="sm" />
                <span class="cmd mono truncate" title={command.summary}>{command.summary}</span>
                <span class="bar"><TargetBar counts={command.target_counts} total={command.targets.length} /></span>
                <span class="when muted small" title={command.created_at}>{relativeTime(command.created_at, clock.now)}</span>
              </a>
            </li>
          {/each}
        </ul>
      {:else}
        <div class="card-body"><div class="skeleton" style="height: 160px"></div></div>
      {/if}
    </section>

    <section class="card">
      <div class="card-header">
        <h2>Fleet</h2>
        <a class="small" href="#/agents">Manage</a>
      </div>
      {#if agents.length === 0 && overview}
        <Empty icon="plug" title="No agents registered">Install and start an agent; it connects outbound to this control plane and appears here.</Empty>
      {:else}
        <ul class="list">
          {#each agents.slice(0, 10) as agent (agent.id)}
            <li>
              <a class="item fleet" href="#/agents/{encodeURIComponent(agent.id)}">
                <span class="agent truncate">
                  <span class="aid truncate">{agent.id}</span>
                  <span class="muted small truncate">{agent.hostname} · {agent.os}/{agent.arch}</span>
                </span>
                <span class="presence">
                  <StatusBadge status={agent.status} size="sm" />
                  {#if agent.status !== 'online'}
                    <span class="muted small" title={agent.last_seen_at ?? ''}>{relativeTime(agent.last_seen_at, clock.now)}</span>
                  {/if}
                </span>
              </a>
            </li>
          {/each}
        </ul>
        {#if agents.length > 10}
          <div class="more"><a class="small" href="#/agents">+{agents.length - 10} more agents</a></div>
        {/if}
      {/if}
    </section>
  </div>
</div>

<style>
  .stats {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 1px;
    background: var(--border);
    overflow: hidden;
  }
  .stat {
    padding: 20px;
    display: flex;
    flex-direction: column;
    gap: 7px;
    background: var(--surface);
  }
  .stat-head {
    color: var(--text-2);
    font-weight: 500;
    font-size: 13px;
  }
  .value {
    font-size: 34px;
    font-weight: 600;
    letter-spacing: -0.045em;
    font-variant-numeric: tabular-nums;
    line-height: 1.15;
  }
  .of {
    font-size: 18px;
    color: var(--muted);
    margin-left: 6px;
    font-weight: 450;
  }
  .meta {
    font-size: 12px;
    color: var(--muted);
  }
  .warn {
    color: var(--warning);
  }
  .bad {
    color: var(--danger);
  }
  .sk {
    height: 52px;
  }
  .grid {
    display: grid;
    grid-template-columns: minmax(0, 1.6fr) minmax(0, 1fr);
    gap: 20px;
    align-items: start;
  }
  .list {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  li + li {
    border-top: 1px solid var(--border);
  }
  .item {
    display: flex;
    align-items: center;
    gap: 12px;
    min-height: 64px;
    padding: 10px 18px;
    color: var(--text);
    text-decoration: none;
  }
  .item:hover {
    background: var(--surface-2);
  }
  .command {
    display: grid;
    grid-template-columns: 78px minmax(0, 1fr) 116px 62px;
    justify-items: start;
  }
  .cmd {
    max-width: 100%;
  }
  .when {
    justify-self: end;
  }
  .agent, .presence {
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .agent {
    flex: 1;
    min-width: 0;
  }
  .aid {
    font-weight: 550;
  }
  .presence {
    align-items: flex-end;
  }
  .more {
    padding: 0 18px 12px;
  }
  @media (max-width: 1100px) {
    .grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  @media (max-width: 1050px) {
    .stats {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
  @media (max-width: 600px) {
    .stat, .item {
      padding: 12px 14px;
    }
    .value {
      font-size: 28px;
    }
    .command {
      grid-template-columns: minmax(0, 1fr) auto;
      gap: 6px 12px;
    }
    .cmd {
      grid-row: 1;
    }
    .when {
      grid-column: 2;
      grid-row: 1;
    }
    .bar {
      justify-self: end;
    }
  }
</style>
