<script lang="ts">
  import { untrack } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import { debounce, subscribe } from '../lib/live.svelte';
  import { clock } from '../lib/now.svelte';
  import { can } from '../lib/session.svelte';
  import { setDraft } from '../lib/draft.svelte';
  import { navigate } from '../lib/router.svelte';
  import { toast } from '../lib/toast.svelte';
  import { dateTime, duration, relativeTime } from '../lib/format';
  import type { AgentDetail } from '../lib/types';
  import Icon from '../components/Icon.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import Labels from '../components/Labels.svelte';
  import CopyButton from '../components/CopyButton.svelte';
  import Empty from '../components/Empty.svelte';
  import ErrorBanner from '../components/ErrorBanner.svelte';
  import Modal from '../components/Modal.svelte';

  let { params }: { params: Record<string, string> } = $props();
  const agentId = $derived(params.id);

  type Tab = 'overview' | 'desktop' | 'terminal' | 'files';

  // The interactive views load on first use: the terminal alone brings xterm.js.
  const views = {
    desktop: () => import('../components/RemoteDesktop.svelte'),
    terminal: () => import('../components/RemoteTerminal.svelte'),
    files: () => import('../components/files/FileBrowser.svelte'),
  };
  const tab = $derived<Tab>((['desktop', 'terminal', 'files'] as const).find((t) => t === params.tab) ?? 'overview');
  const tabs = $derived(
    [
      { id: 'overview', label: 'Overview', icon: 'overview', show: true },
      { id: 'desktop', label: 'Desktop', icon: 'monitor', show: can('desktop') },
      { id: 'terminal', label: 'Terminal', icon: 'terminal', show: can('terminal') },
      { id: 'files', label: 'Files', icon: 'folder', show: can('files') },
    ].filter((t) => t.show),
  );

  /** Why an interactive feature cannot be used right now, if it cannot. */
  function unavailable(feature: string): string {
    if (!detail) return '';
    if (!detail.agent.connected) return 'The agent is offline. It reconnects automatically when its host is back.';
    if (!(detail.agent.capabilities ?? []).includes(feature)) {
      return `This agent does not offer ${feature} access. It may be disabled with AGENT_DISABLED_FEATURES, or the agent needs an upgrade.`;
    }
    return '';
  }

  let detail = $state<AgentDetail | null>(null);
  let error = $state('');
  let notFound = $state(false);
  let confirmReset = $state(false);
  let resetting = $state(false);

  async function load() {
    try {
      detail = await api.agent(agentId);
      error = '';
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) notFound = true;
      else error = err instanceof Error ? err.message : 'Failed to load agent';
    }
  }

  $effect(() => {
    const id = agentId;
    untrack(load);
    const refresh = debounce(load, 300);
    const unsubscribe = subscribe((event) => {
      if (event.type === 'resync' || event.agent_id === id || event.type === 'command') refresh();
    });
    return unsubscribe;
  });

  function runHere() {
    setDraft([agentId]);
    navigate('/run');
  }

  async function resetIdentity() {
    resetting = true;
    try {
      await api.resetAgentIdentity(agentId);
      toast('Certificate binding reset. The next certificate the agent presents will be trusted.', 'success');
      confirmReset = false;
      await load();
    } catch (err) {
      toast(err instanceof Error ? err.message : 'Reset failed', 'error');
    } finally {
      resetting = false;
    }
  }
</script>

<div class={['page', { fill: tab !== 'overview' }]}>
  <a class="back small" href="#/agents"><Icon name="chevronLeft" size={14} /> Agents</a>

  {#if notFound}
    <div class="card"><Empty icon="server" title="Agent not found">No agent with id <code>{agentId}</code> is registered.</Empty></div>
  {:else}
    {#if error}<ErrorBanner message={error} onretry={load} />{/if}

    <div class="page-header">
      <div class="title">
        <div>
          <div class="row">
            <h1>{agentId}</h1>
            {#if detail && tab !== 'overview'}<StatusBadge status={detail.agent.status} />{/if}
          </div>
          <div class="subtitle">{detail ? `${detail.agent.hostname} · ${detail.agent.os}/${detail.agent.arch}` : 'Loading…'}</div>
        </div>
      </div>
      <div class="toolbar">
        {#if can('manage_agents') && detail?.agent.identity_bound}
          <button class="btn" onclick={() => (confirmReset = true)}><Icon name="key" size={14} /> Reset certificate binding</button>
        {/if}
        {#if can('run_commands')}
          <button class="btn primary" onclick={runHere}><Icon name="play" size={14} /> Run command</button>
        {/if}
      </div>
    </div>

    {#if tabs.length > 1}
      <nav class="tabs" aria-label="Agent views">
        {#each tabs as item (item.id)}
          <a
            class={['tab', { active: tab === item.id }]}
            href={item.id === 'overview' ? `#/agents/${encodeURIComponent(agentId)}` : `#/agents/${encodeURIComponent(agentId)}/${item.id}`}
            aria-current={tab === item.id ? 'page' : undefined}
          >
            <Icon name={item.icon} size={14} />
            {item.label}
          </a>
        {/each}
      </nav>
    {/if}

    {#if tab !== 'overview'}
      {#if !detail}
        <div class="skeleton fill-panel"></div>
      {:else if unavailable(tab)}
        <div class="card">
          <Empty icon={tab === 'files' ? 'folder' : tab === 'desktop' ? 'monitor' : 'terminal'} title="Not available">{unavailable(tab)}</Empty>
        </div>
      {:else}
        {#await views[tab]()}
          <div class="skeleton fill-panel"></div>
        {:then { default: View }}
          {#key agentId}<div class="fill-panel" class:files={tab === 'files'}><View {agentId} /></div>{/key}
        {:catch}
          <div class="card">
            <Empty icon="alert" title="Could not load this view">
              The console may have been updated. Reload the page to fetch the latest version.
            </Empty>
          </div>
        {/await}
      {/if}
    {:else if detail}
      {@const agent = detail.agent}
      <div class="card info">
        <div class="cell">
          <span class="k">Status</span>
          <span class="v"><StatusBadge status={agent.status} /></span>
        </div>
        <div class="cell">
          <span class="k">Control stream</span>
          <span class="v">{agent.connected ? 'Connected' : 'Disconnected'}</span>
        </div>
        <div class="cell">
          <span class="k">Last seen</span>
          <span class="v" title={dateTime(agent.last_seen_at)}>{relativeTime(agent.last_seen_at, clock.now)}</span>
        </div>
        <div class="cell">
          <span class="k">First registered</span>
          <span class="v" title={dateTime(agent.created_at)}>{relativeTime(agent.created_at, clock.now)}</span>
        </div>
        <div class="cell">
          <span class="k">Agent version</span>
          <span class="v mono">{agent.version}</span>
        </div>
        <div class="cell">
          <span class="k">Platform</span>
          <span class="v mono">{agent.os}/{agent.arch}</span>
        </div>
        <div class="cell wide">
          <span class="k">Certificate fingerprint (SHA-256)</span>
          <span class="v mono fp">
            {#if agent.identity_bound}
              <span class="truncate" title={agent.fingerprint}>{agent.fingerprint}</span>
              <CopyButton text={agent.fingerprint} label="Copy fingerprint" />
            {:else}
              <span class="warn">Unbound: the next valid certificate will be trusted</span>
            {/if}
          </span>
        </div>
        <div class="cell wide">
          <span class="k">Labels</span>
          <span class="v"><Labels labels={agent.labels} max={20} /></span>
        </div>
      </div>

      <div class="grid">
        <section class="card">
          <div class="card-header">
            <h2>Recent jobs</h2>
            <a class="small" href="#/commands?agent={encodeURIComponent(agentId)}">All commands for this agent</a>
          </div>
          {#if detail.recent_targets.length === 0}
            <Empty icon="terminal" title="No jobs yet" />
          {:else}
            <div class="table-wrap">
              <table class="table">
                <thead>
                  <tr><th>Status</th><th>Command</th><th>By</th><th class="shrink">Started</th><th class="shrink">Duration</th><th class="shrink">Exit</th></tr>
                </thead>
                <tbody>
                  {#each detail.recent_targets as target (target.id)}
                    <tr class="clickable" onclick={() => navigate(`/commands/${target.command_id}?target=${target.id}`)}>
                      <td class="phase shrink"><StatusBadge status={target.status} size="sm" /></td>
                      <td class="mono small cmd"><span class="truncate" title={target.summary}>{target.summary}</span></td>
                      <td class="author small muted">{target.created_by}</td>
                      <td class="started shrink small muted" title={dateTime(target.started_at ?? target.created_at)}>{relativeTime(target.started_at ?? target.created_at, clock.now)}</td>
                      <td class="elapsed shrink small">{duration(target.started_at, target.finished_at, clock.now)}</td>
                      <td class="exit shrink mono small">{target.exit_code ?? '—'}</td>
                    </tr>
                  {/each}
                </tbody>
              </table>
            </div>
          {/if}
        </section>

        <section class="card">
          <div class="card-header"><h2>Connection history</h2></div>
          {#if detail.sessions.length === 0}
            <Empty icon="plug" title="No sessions recorded" />
          {:else}
            <ol class="timeline">
              {#each detail.sessions as session (session.id)}
                <li class:open={!session.disconnected_at}>
                  <div class="entry">
                    <div class="row">
                      <strong>{session.disconnected_at ? 'Session' : 'Connected'}</strong>
                      <span class="muted small">{relativeTime(session.connected_at, clock.now)}</span>
                    </div>
                    <div class="muted small">
                      {dateTime(session.connected_at)} · {duration(session.connected_at, session.disconnected_at, clock.now)}
                      {#if session.disconnect_reason} · {session.disconnect_reason}{/if}
                    </div>
                    <div class="mono small addr">{session.remote_addr}</div>
                  </div>
                </li>
              {/each}
            </ol>
          {/if}
        </section>
      </div>
    {:else if !error}
      <div class="skeleton" style="height: 160px"></div>
    {/if}
  {/if}
</div>

<Modal bind:open={confirmReset} title="Reset certificate binding?">
  <p>
    Agent <strong>{agentId}</strong> is bound to its current client certificate. Resetting lets the next connection that
    presents <em>any</em> certificate signed by your CA claim this agent id — use it after rotating the agent's certificate.
  </p>
  {#snippet footer()}
    <button class="btn ghost" onclick={() => (confirmReset = false)}>Keep binding</button>
    <button class="btn danger" disabled={resetting} onclick={resetIdentity}>Reset binding</button>
  {/snippet}
</Modal>

<style>
  .page.fill {
    height: 100dvh;
    max-width: none;
    padding-bottom: 20px;
    gap: 14px;
  }
  .fill-panel {
    flex: 1;
    min-height: 420px;
  }
  .tabs {
    overflow-x: auto;
    flex: none;
    display: flex;
    gap: 2px;
    border-bottom: 1px solid var(--border);
    margin-top: -6px;
  }
  .tab {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    padding: 9px 14px;
    color: var(--muted);
    font-weight: 500;
    font-size: 13.5px;
    border-bottom: 2px solid transparent;
    margin-bottom: -1px;
    text-decoration: none;
  }
  .tab:hover {
    color: var(--text);
  }
  .tab.active {
    color: var(--text);
    border-bottom-color: var(--accent);
  }
  .back {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    color: var(--muted);
    width: fit-content;
  }
  .title {
    min-width: 0;
  }
  .info {
    display: grid;
    grid-template-columns: repeat(6, minmax(0, 1fr));
    gap: 1px;
    background: var(--border);
    overflow: hidden;
  }
  .cell {
    background: var(--surface);
    padding: 14px 16px;
    display: flex;
    flex-direction: column;
    gap: 6px;
    min-width: 0;
  }
  .cell.wide {
    grid-column: span 3;
  }
  .k {
    font-size: 11.5px;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--muted);
    font-weight: 600;
  }
  .v {
    font-weight: 500;
    min-width: 0;
  }
  .fp {
    display: flex;
    align-items: center;
    gap: 4px;
    font-size: 12px;
  }
  .warn {
    color: var(--warning);
    font-family: var(--font-sans);
  }
  .grid {
    display: grid;
    grid-template-columns: minmax(0, 1.7fr) minmax(0, 1fr);
    gap: 14px;
    align-items: start;
  }
  .cmd {
    max-width: 340px;
  }
  .cmd .truncate {
    display: block;
  }
  .timeline {
    list-style: none;
    margin: 0;
    padding: 16px 18px;
    display: flex;
    flex-direction: column;
    gap: 16px;
  }
  .timeline li + li {
    border-top: 1px solid var(--border);
    padding-top: 16px;
  }
  .open strong {
    color: var(--success);
  }
  .entry {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }
  .addr {
    color: var(--text-2);
  }
  code {
    font-size: 12px;
  }
  @media (max-width: 1100px) {
    .info {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
    .cell.wide {
      grid-column: span 2;
    }
    .grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  @container (max-width: 850px) {
    tbody tr {
      grid-template-columns: minmax(0, 1fr) auto;
      grid-template-areas: 'cmd phase' 'author started' 'elapsed exit';
    }
    .cmd { grid-area: cmd; }
    .phase { grid-area: phase; }
    .author { grid-area: author; }
    .started { grid-area: started; }
    .elapsed { grid-area: elapsed; }
    .exit { grid-area: exit; }
    .phase, .started, .exit { text-align: right; }
    .author::before { content: 'By '; }
    .elapsed::before { content: 'Duration '; }
    .exit::before { content: 'Exit '; }
  }
  @media (max-width: 900px) {
    .page.fill {
      height: auto;
    }
    .fill-panel {
      flex: none;
      height: calc(100dvh - var(--nav-height) - 70px);
    }
    .fill-panel.files {
      min-height: 580px;
    }
    .tab {
      min-height: 44px;
      justify-content: center;
    }
    .title, .v {
      overflow-wrap: anywhere;
    }
    .title .row {
      flex-wrap: wrap;
    }
  }
  @media (max-width: 520px) {
    .tab {
      padding: 10px 3px;
      flex: auto;
      font-size: 13px;
    }
    .tab :global(svg) {
      display: none;
    }
  }
</style>
