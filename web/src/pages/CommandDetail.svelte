<script lang="ts">
  import { untrack } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import { debounce, subscribe } from '../lib/live.svelte';
  import { clock } from '../lib/now.svelte';
  import { can } from '../lib/session.svelte';
  import { setDraft } from '../lib/draft.svelte';
  import { navigate, route } from '../lib/router.svelte';
  import { toast } from '../lib/toast.svelte';
  import { dateTime, duration, isActiveStatus, relativeTime } from '../lib/format';
  import type { Command, CommandTarget } from '../lib/types';
  import Icon from '../components/Icon.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import TargetBar from '../components/TargetBar.svelte';
  import CopyButton from '../components/CopyButton.svelte';
  import Terminal from '../components/Terminal.svelte';
  import Empty from '../components/Empty.svelte';
  import ErrorBanner from '../components/ErrorBanner.svelte';
  import Modal from '../components/Modal.svelte';

  let { params }: { params: Record<string, string> } = $props();
  const commandId = $derived(params.id);

  let command = $state<Command | null>(null);
  let error = $state('');
  let notFound = $state(false);
  let selectedId = $state(route.query.get('target') ?? '');
  let confirmCancel = $state(false);
  let cancelReason = $state('');
  let cancelling = $state(false);
  let showEnv = $state(false);

  async function load() {
    try {
      command = await api.command(commandId);
      error = '';
      if (!selectedId || !command.targets.some((t) => t.id === selectedId)) {
        selectedId = (command.targets.find((t) => t.status !== 'succeeded') ?? command.targets[0])?.id ?? '';
      }
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) notFound = true;
      else error = err instanceof Error ? err.message : 'Failed to load command';
    }
  }

  $effect(() => {
    const id = commandId;
    untrack(load);
    const refresh = debounce(load, 250);
    const unsubscribe = subscribe((event) => {
      if (event.type === 'resync') return refresh();
      if (event.type !== 'command') return;
      if (event.command_id === id || command?.targets.some((t) => t.id === event.target_id)) refresh();
    });
    // Safety net in case an event is missed while the command is active.
    const timer = setInterval(() => {
      if (command && isActiveStatus(command.status)) load();
    }, 10000);
    return () => {
      unsubscribe();
      clearInterval(timer);
    };
  });

  const selected = $derived(command?.targets.find((t) => t.id === selectedId) ?? null);
  const active = $derived(command ? isActiveStatus(command.status) : false);
  const envEntries = $derived(Object.entries(command?.spec.environment ?? {}));

  function onTargetStatus(update: CommandTarget) {
    if (!command) return;
    const target = command.targets.find((t) => t.id === update.id);
    if (target && target.status !== update.status) {
      Object.assign(target, update);
      void load();
    }
  }

  async function cancel() {
    if (!command) return;
    cancelling = true;
    try {
      const res = await api.cancelCommand(command.id, cancelReason.trim());
      command = res.command;
      toast(res.cancelled ? 'Command cancelled' : 'Command had already finished', res.cancelled ? 'success' : 'info');
      confirmCancel = false;
    } catch (err) {
      toast(err instanceof Error ? err.message : 'Cancel failed', 'error');
    } finally {
      cancelling = false;
    }
  }

  function runAgain() {
    if (!command) return;
    setDraft(
      command.targets.map((t) => t.agent_id),
      command.spec,
    );
    navigate('/run');
  }

  function selectTarget(id: string) {
    selectedId = id;
    const query = new URLSearchParams(route.query);
    query.set('target', id);
    history.replaceState(null, '', `#/commands/${commandId}?${query}`);
  }
</script>

<div class="page">
  <a class="back small" href="#/commands"><Icon name="chevronLeft" size={14} /> Commands</a>

  {#if notFound}
    <div class="card"><Empty icon="terminal" title="Command not found">It may have been removed, or the link is wrong.</Empty></div>
  {:else}
    {#if error}<ErrorBanner message={error} onretry={load} />{/if}

    {#if command}
      <div class="page-header">
        <div class="headline">
          <div class="row"><StatusBadge status={command.status} /><span class="muted small">{command.spec.shell ? 'Shell command' : 'Executable'}</span></div>
          <div class="summary mono" title={command.summary}>
            <span class="prompt">$</span>
            {command.summary}
            <CopyButton text={command.summary} label="Copy command" />
          </div>
          <div class="meta muted small">
            <span>by <strong>{command.created_by}</strong></span>
            <span title={dateTime(command.created_at)}>{relativeTime(command.created_at, clock.now)}</span>
            <span class="mono">id {command.id.slice(0, 8)}<CopyButton text={command.id} label="Copy command id" /></span>
          </div>
        </div>
        <div class="toolbar">
          {#if can('run_commands')}
            <button class="btn" onclick={runAgain}><Icon name="rerun" size={14} /> Run again</button>
          {/if}
          {#if can('cancel_commands') && active}
            <button class="btn danger" onclick={() => (confirmCancel = true)}><Icon name="stop" size={13} /> Cancel</button>
          {/if}
        </div>
      </div>

      <div class="card spec">
        <div class="cell">
          <span class="k">Targets</span>
          <span class="v"><TargetBar counts={command.target_counts} total={command.targets.length} /></span>
        </div>
        <div class="cell">
          <span class="k">Timeout</span>
          <span class="v">{command.spec.timeout_seconds ? `${command.spec.timeout_seconds}s` : 'None'}</span>
        </div>
        <div class="cell">
          <span class="k">Working directory</span>
          <span class="v mono truncate" title={command.spec.working_dir}>{command.spec.working_dir || 'Agent default'}</span>
        </div>
        <div class="cell">
          <span class="k">Environment</span>
          <span class="v">
            {#if envEntries.length === 0}
              None
            {:else}
              <button class="link" onclick={() => (showEnv = !showEnv)}>{envEntries.length} variable{envEntries.length === 1 ? '' : 's'} {showEnv ? '▴' : '▾'}</button>
            {/if}
          </span>
        </div>
        <div class="cell">
          <span class="k">Idempotency key</span>
          <span class="v mono truncate small" title={command.idempotency_key}>{command.idempotency_key}</span>
        </div>
        {#if showEnv && envEntries.length}
          <div class="cell full">
            <div class="env mono">
              {#each envEntries as [key, value] (key)}
                <div><span class="ek">{key}</span>=<span>{value}</span></div>
              {/each}
            </div>
          </div>
        {/if}
      </div>

      <div class="workspace">
        <aside class="card targets">
          <div class="card-header"><h2>Agents</h2><span class="muted small">{command.targets.length}</span></div>
          <ul>
            {#each command.targets as target (target.id)}
              <li>
                <button class={['target', { active: target.id === selectedId }]} onclick={() => selectTarget(target.id)}>
                  <span class="tid truncate">{target.agent_id}</span>
                  <StatusBadge status={target.status} size="sm" />
                  <span class="tmeta muted small">
                    {#if target.started_at}{duration(target.started_at, target.finished_at, clock.now)}{:else}not started{/if}
                    {#if target.exit_code !== null} · exit {target.exit_code}{/if}
                  </span>
                </button>
              </li>
            {/each}
          </ul>
        </aside>

        <section class="output">
          {#if selected}
            <div class="output-head">
              <div>
                <a class="agent-link" href="#/agents/{encodeURIComponent(selected.agent_id)}">{selected.agent_id}</a>
                <span class="muted small">
                  {#if selected.started_at}started {dateTime(selected.started_at)}{:else}waiting to start{/if}
                  {#if selected.finished_at} · finished after {duration(selected.started_at, selected.finished_at)}{/if}
                </span>
              </div>
              <div class="row">
                {#if selected.exit_code !== null}<span class={['exit', selected.exit_code === 0 ? 'ok' : 'bad']}>exit {selected.exit_code}</span>{/if}
                <StatusBadge status={selected.status} />
              </div>
            </div>
            {#if selected.error}
              <div class="target-error"><Icon name="alert" size={14} /> {selected.error}</div>
            {/if}
            <Terminal target={selected} onstatus={onTargetStatus} />
          {:else}
            <div class="card"><Empty icon="terminal" title="Select an agent to see its output" /></div>
          {/if}
        </section>
      </div>
    {:else if !error}
      <div class="skeleton" style="height: 320px"></div>
    {/if}
  {/if}
</div>

<Modal bind:open={confirmCancel} title="Cancel this command?">
  <p>Jobs still queued will not start, and running processes are terminated on their agents. Finished results are kept.</p>
  <label class="field">
    <span class="field-label">Reason (optional, recorded in the audit log)</span>
    <input class="input" placeholder="e.g. wrong target" bind:value={cancelReason} maxlength="500" />
  </label>
  {#snippet footer()}
    <button class="btn ghost" onclick={() => (confirmCancel = false)}>Keep running</button>
    <button class="btn danger" disabled={cancelling} onclick={cancel}>Cancel command</button>
  {/snippet}
</Modal>

<style>
  .back {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    color: var(--muted);
    width: fit-content;
  }
  .headline {
    display: flex;
    flex-direction: column;
    gap: 8px;
    min-width: 0;
    flex: 1;
  }
  .summary {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 17px;
    font-weight: 500;
    word-break: break-all;
  }
  .prompt {
    color: var(--accent);
  }
  .meta {
    display: flex;
    gap: 14px;
    flex-wrap: wrap;
    align-items: center;
  }
  .meta .mono {
    display: inline-flex;
    align-items: center;
  }
  .spec {
    display: grid;
    grid-template-columns: 1.3fr 0.7fr 1.2fr 0.9fr 1.3fr;
    gap: 1px;
    background: var(--border);
    overflow: hidden;
  }
  .cell {
    background: var(--surface);
    padding: 12px 16px;
    display: flex;
    flex-direction: column;
    gap: 6px;
    min-width: 0;
  }
  .cell.full {
    grid-column: 1 / -1;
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
  .link {
    border: none;
    background: none;
    color: var(--accent);
    font: inherit;
    padding: 0;
    cursor: pointer;
  }
  .env {
    display: flex;
    flex-direction: column;
    gap: 2px;
    color: var(--text-2);
  }
  .ek {
    color: var(--accent);
  }
  .workspace {
    display: grid;
    grid-template-columns: 280px minmax(0, 1fr);
    gap: 14px;
    align-items: start;
  }
  .targets ul {
    list-style: none;
    margin: 0;
    padding: 6px;
    max-height: 62vh;
    overflow: auto;
  }
  .target {
    width: 100%;
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 4px 8px;
    align-items: center;
    padding: 10px;
    border-radius: 8px;
    border: 1px solid transparent;
    background: none;
    color: var(--text);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .target:hover {
    background: var(--surface-2);
  }
  .target.active {
    background: var(--accent-soft);
    border-color: color-mix(in srgb, var(--accent) 35%, transparent);
  }
  .tid {
    font-weight: 600;
  }
  .tmeta {
    grid-column: 1 / -1;
  }
  .output {
    display: flex;
    flex-direction: column;
    gap: 10px;
    min-width: 0;
  }
  .output-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }
  .output-head > div:first-child {
    display: flex;
    flex-direction: column;
  }
  .agent-link {
    font-weight: 600;
    font-size: 15px;
    color: var(--text);
  }
  .exit {
    font-family: var(--font-mono);
    font-size: 12px;
    padding: 2px 8px;
    border-radius: 6px;
  }
  .exit.ok {
    color: var(--success);
    background: var(--success-soft);
  }
  .exit.bad {
    color: var(--danger);
    background: var(--danger-soft);
  }
  .target-error {
    display: flex;
    gap: 8px;
    align-items: center;
    color: var(--danger);
    background: var(--danger-soft);
    padding: 8px 12px;
    border-radius: var(--radius-sm);
    font-family: var(--font-mono);
    font-size: 12.5px;
  }
  @media (max-width: 1100px) {
    .spec {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
    .spec .cell:nth-child(5) {
      grid-column: 1 / -1;
    }
    .workspace {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  @media (max-width: 600px) {
    .output-head {
      flex-wrap: wrap;
      gap: 6px;
    }
    .agent-link {
      display: flex;
      align-items: center;
      min-height: 44px;
      overflow-wrap: anywhere;
    }
    .exit {
      white-space: nowrap;
    }
    .headline {
      flex-basis: 100%;
    }
  }
</style>
