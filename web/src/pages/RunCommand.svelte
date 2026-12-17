<script lang="ts">
  import { untrack } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import { debounce, subscribe } from '../lib/live.svelte';
  import { can } from '../lib/session.svelte';
  import { takeDraft } from '../lib/draft.svelte';
  import { navigate } from '../lib/router.svelte';
  import { toast } from '../lib/toast.svelte';
  import { newIdempotencyKey } from '../lib/format';
  import type { Agent, CommandSpec } from '../lib/types';
  import Icon from '../components/Icon.svelte';
  import StatusBadge from '../components/StatusBadge.svelte';
  import Empty from '../components/Empty.svelte';
  import ErrorBanner from '../components/ErrorBanner.svelte';

  let { params: _params }: { params: Record<string, string> } = $props();

  const initial = takeDraft();

  let agents = $state<Agent[] | null>(null);
  let loadError = $state('');
  let selected = $state<Set<string>>(new Set(initial.agentIds));
  let search = $state('');

  let mode = $state<'shell' | 'exec'>(initial.spec && !initial.spec.shell ? 'exec' : 'shell');
  let shellCommand = $state(initial.spec?.shell ? initial.spec.shell_command : '');
  let executable = $state(initial.spec && !initial.spec.shell ? initial.spec.executable : '');
  let argsText = $state(initial.spec && !initial.spec.shell ? initial.spec.args.join('\n') : '');
  let timeout = $state(initial.spec?.timeout_seconds ?? 300);
  let workingDir = $state(initial.spec?.working_dir ?? '');
  let env = $state<{ key: string; value: string }[]>(
    Object.entries(initial.spec?.environment ?? {}).map(([key, value]) => ({ key, value })),
  );
  let showAdvanced = $state(Boolean(initial.spec && (initial.spec.working_dir || Object.keys(initial.spec.environment).length)));
  let idempotencyKey = $state(newIdempotencyKey());

  let submitting = $state(false);
  let submitError = $state('');

  async function loadAgents() {
    try {
      agents = await api.agents();
      loadError = '';
    } catch (err) {
      loadError = err instanceof Error ? err.message : 'Failed to load agents';
    }
  }

  $effect(() => {
    untrack(loadAgents);
    const refresh = debounce(loadAgents, 400);
    return subscribe((event) => {
      if (event.type === 'agent' || event.type === 'resync') refresh();
    });
  });

  // Any edit to the command makes it a new submission.
  $effect(() => {
    void [mode, shellCommand, executable, argsText, timeout, workingDir, JSON.stringify(env), [...selected].join(',')];
    untrack(() => {
      idempotencyKey = newIdempotencyKey();
      submitError = '';
    });
  });

  const labelOptions = $derived.by(() => {
    const seen = new Map<string, number>();
    for (const a of agents ?? []) {
      for (const [k, v] of Object.entries(a.labels)) {
        const key = `${k}=${v}`;
        seen.set(key, (seen.get(key) ?? 0) + 1);
      }
    }
    return [...seen.entries()].sort(([a], [b]) => a.localeCompare(b));
  });

  const filtered = $derived.by(() => {
    const q = search.trim().toLowerCase();
    if (!q) return agents ?? [];
    return (agents ?? []).filter((a) =>
      [a.id, a.hostname, a.os, ...Object.entries(a.labels).map(([k, v]) => `${k}=${v}`)].join(' ').toLowerCase().includes(q),
    );
  });

  const selectedAgents = $derived((agents ?? []).filter((a) => selected.has(a.id)));
  const offlineSelected = $derived(selectedAgents.filter((a) => a.status !== 'online'));
  const unknownSelected = $derived(agents ? [...selected].filter((id) => !agents!.some((a) => a.id === id)) : []);

  const args = $derived(argsText.split('\n').filter((line) => line.length > 0));
  const preview = $derived(
    mode === 'shell'
      ? shellCommand.trim()
      : [executable.trim(), ...args.map((a) => (/[\s"']/.test(a) || a === '' ? JSON.stringify(a) : a))].join(' ').trim(),
  );

  const validation = $derived.by(() => {
    if (selected.size === 0) return 'Select at least one agent.';
    if (unknownSelected.length) return `Unknown agent: ${unknownSelected[0]}`;
    if (mode === 'shell' && !shellCommand.trim()) return 'Enter a shell command.';
    if (mode === 'exec' && !executable.trim()) return 'Enter an executable path.';
    if (!Number.isInteger(timeout) || timeout < 0 || timeout > 604800) return 'Timeout must be between 0 and 604800 seconds.';
    const keys = env.filter((e) => e.key.trim() || e.value).map((e) => e.key.trim());
    if (keys.some((k) => !k || /[=\s]/.test(k))) return 'Environment variable names must be non-empty without "=" or spaces.';
    if (new Set(keys).size !== keys.length) return 'Environment variable names must be unique.';
    return '';
  });

  function toggle(id: string) {
    const next = new Set(selected);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    selected = next;
  }

  function selectWhere(predicate: (a: Agent) => boolean) {
    const next = new Set(selected);
    for (const a of agents ?? []) if (predicate(a)) next.add(a.id);
    selected = next;
  }

  function selectLabel(label: string) {
    const [k, v] = label.split(/=(.*)/s);
    const matching = (agents ?? []).filter((a) => a.labels[k] === v);
    const allSelected = matching.every((a) => selected.has(a.id));
    const next = new Set(selected);
    for (const a of matching) {
      if (allSelected) next.delete(a.id);
      else next.add(a.id);
    }
    selected = next;
  }

  function buildSpec(): CommandSpec {
    const environment: Record<string, string> = {};
    for (const { key, value } of env) if (key.trim()) environment[key.trim()] = value;
    return {
      shell: mode === 'shell',
      shell_command: mode === 'shell' ? shellCommand : '',
      executable: mode === 'exec' ? executable.trim() : '',
      args: mode === 'exec' ? args : [],
      timeout_seconds: timeout,
      working_dir: workingDir.trim(),
      environment,
    };
  }

  async function submit(event?: Event) {
    event?.preventDefault();
    if (validation || submitting) return;
    submitting = true;
    submitError = '';
    try {
      // The same idempotency key is reused if this request is retried, so a
      // flaky network can never dispatch the command twice.
      const queued = offlineSelected.length;
      const res = await api.createCommand({ idempotency_key: idempotencyKey, agent_ids: [...selected], spec: buildSpec() });
      const count = res.command.targets.length;
      let message = `Command dispatched to ${count} agent${count === 1 ? '' : 's'}`;
      if (queued === count) message = `Command queued for ${count} offline agent${count === 1 ? '' : 's'}`;
      else if (queued > 0) message += ` (${queued} queued until reconnect)`;
      toast(
        res.deduplicated ? 'This command was already submitted, so it was not dispatched again. Showing the original run.' : message,
        res.deduplicated ? 'info' : 'success',
      );
      navigate(`/commands/${res.command.id}`);
    } catch (err) {
      submitError = err instanceof ApiError || err instanceof Error ? err.message : 'Failed to submit command';
    } finally {
      submitting = false;
    }
  }

  function onKeydown(event: KeyboardEvent) {
    if ((event.metaKey || event.ctrlKey) && event.key === 'Enter') void submit(event);
  }
</script>

<svelte:window onkeydown={onKeydown} />

<div class="page">
  <div class="page-header">
    <div>
      <h1>Run command</h1>
      <div class="subtitle">Dispatch a command to one or more agents. Offline agents run it when they reconnect.</div>
    </div>
  </div>

  {#if !can('run_commands')}
    <div class="card"><Empty icon="shield" title="You do not have permission to run commands">Ask an administrator for the operator role.</Empty></div>
  {:else}
    {#if loadError}<ErrorBanner message={loadError} onretry={loadAgents} />{/if}

    <form class="layout" onsubmit={submit}>
      <section class="card picker">
        <div class="card-header">
          <h2>Targets</h2>
          <span class="muted small">{selected.size} selected</span>
        </div>
        <div class="picker-tools">
          <input class="input" placeholder="Filter agents…" bind:value={search} />
          <div class="row wrap">
            <button type="button" class="btn sm" onclick={() => selectWhere((a) => a.status === 'online')}>All online</button>
            <button type="button" class="btn sm" onclick={() => selectWhere((a) => filtered.includes(a))} disabled={!search}>All matching</button>
            <button type="button" class="btn sm ghost" onclick={() => (selected = new Set())} disabled={selected.size === 0}>Clear</button>
          </div>
          {#if labelOptions.length}
            <div class="labels">
              {#each labelOptions as [label, count] (label)}
                {@const [k, v] = label.split(/=(.*)/s)}
                {@const matching = (agents ?? []).filter((a) => a.labels[k] === v)}
                <button
                  type="button"
                  class={['chip', { active: matching.length > 0 && matching.every((a) => selected.has(a.id)) }]}
                  title="Select agents labelled {label}"
                  onclick={() => selectLabel(label)}
                >
                  <Icon name="tag" size={11} />{label} <span class="muted">{count}</span>
                </button>
              {/each}
            </div>
          {/if}
        </div>
        <ul class="agents">
          {#if agents === null}
            <li class="pad"><div class="skeleton" style="height: 120px"></div></li>
          {:else if agents.length === 0}
            <li><Empty icon="plug" title="No agents registered" /></li>
          {:else}
            {#each filtered as agent (agent.id)}
              <li>
                <label class={['agent', { on: selected.has(agent.id) }]}>
                  <input class="checkbox" type="checkbox" checked={selected.has(agent.id)} onchange={() => toggle(agent.id)} />
                  <span class="name">
                    <span class="aid truncate">{agent.id}</span>
                    <span class="muted small truncate">{agent.hostname} · {agent.os}/{agent.arch}</span>
                  </span>
                  <StatusBadge status={agent.status} size="sm" />
                </label>
              </li>
            {/each}
          {/if}
        </ul>
      </section>

      <section class="card composer">
        <div class="card-header">
          <h2>Command</h2>
          <div class="segmented">
            <button type="button" class:active={mode === 'shell'} onclick={() => (mode = 'shell')}><Icon name="terminal" size={13} /> Shell</button>
            <button type="button" class:active={mode === 'exec'} onclick={() => (mode = 'exec')}><Icon name="play" size={12} /> Executable</button>
          </div>
        </div>
        <div class="card-body form">
          {#if mode === 'shell'}
            <label class="field">
              <span class="field-label">Shell command</span>
              <!-- svelte-ignore a11y_autofocus -->
              <textarea
                class="textarea"
                rows="5"
                spellcheck="false"
                autofocus
                placeholder={'uname -a && uptime'}
                bind:value={shellCommand}
              ></textarea>
              <span class="field-hint">Runs with <code>/bin/sh -c</code> on Linux/macOS and <code>cmd.exe /C</code> on Windows.</span>
            </label>
          {:else}
            <label class="field">
              <span class="field-label">Executable</span>
              <input class="input mono" spellcheck="false" placeholder="/usr/bin/systemctl" bind:value={executable} />
            </label>
            <label class="field">
              <span class="field-label">Arguments <span class="muted">(one per line, passed verbatim, no shell expansion)</span></span>
              <textarea class="textarea" rows="4" spellcheck="false" placeholder={'status\nnginx'} bind:value={argsText}></textarea>
            </label>
          {/if}

          <div class="grid2">
            <label class="field">
              <span class="field-label">Timeout (seconds)</span>
              <input class="input" type="number" min="0" max="604800" step="1" bind:value={timeout} />
              <span class="field-hint">0 disables the timeout.</span>
            </label>
            <label class="field">
              <span class="field-label">Working directory</span>
              <input class="input mono" spellcheck="false" placeholder="Agent default" bind:value={workingDir} />
            </label>
          </div>

          <button type="button" class="disclosure" onclick={() => (showAdvanced = !showAdvanced)}>
            <Icon name={showAdvanced ? 'chevronDown' : 'chevronRight'} size={14} /> Environment &amp; delivery
            {#if env.length}<span class="chip">{env.length} env</span>{/if}
          </button>
          {#if showAdvanced}
            <div class="advanced">
              <div class="field">
                <span class="field-label">Environment variables</span>
                {#each env as pair, i (i)}
                  <div class="env-row">
                    <input class="input mono" placeholder="NAME" spellcheck="false" bind:value={pair.key} />
                    <input class="input mono" placeholder="value" spellcheck="false" bind:value={pair.value} />
                    <button type="button" class="btn icon ghost" aria-label="Remove variable" onclick={() => env.splice(i, 1)}><Icon name="trash" size={14} /></button>
                  </div>
                {/each}
                <button type="button" class="btn sm add" onclick={() => env.push({ key: '', value: '' })}><Icon name="plus" size={13} /> Add variable</button>
                <span class="field-hint">Added to the agent's environment. Values are stored with the command and visible to viewers.</span>
              </div>
              <label class="field">
                <span class="field-label">Idempotency key</span>
                <div class="row">
                  <input class="input mono" bind:value={idempotencyKey} maxlength="200" />
                  <button type="button" class="btn icon" title="Generate a new key" onclick={() => (idempotencyKey = newIdempotencyKey())}><Icon name="refresh" size={14} /></button>
                </div>
                <span class="field-hint">Resubmitting with the same key returns the original command instead of running it again.</span>
              </label>
            </div>
          {/if}
        </div>

        <div class="submit">
          {#if preview}
            <div class="preview mono truncate" title={preview}><span class="prompt">$</span> {preview}</div>
          {/if}
          {#if offlineSelected.length}
            <div class="note warn"><Icon name="clock" size={14} /> {offlineSelected.length} selected agent{offlineSelected.length === 1 ? ' is' : 's are'} not online; the job is queued until {offlineSelected.length === 1 ? 'it reconnects' : 'they reconnect'}.</div>
          {/if}
          {#if submitError}
            <div class="note error"><Icon name="alert" size={14} /> {submitError}</div>
          {/if}
          <div class="row actions">
            <span class="muted small">{validation || 'Ready to dispatch'}</span>
            <span class="spacer"></span>
            <span class="muted small hint"><span class="kbd">⌘/Ctrl</span> + <span class="kbd">Enter</span></span>
            <button type="submit" class="btn primary" disabled={Boolean(validation) || submitting}>
              <Icon name="play" size={13} />
              {submitting ? 'Dispatching…' : `Run on ${selected.size} agent${selected.size === 1 ? '' : 's'}`}
            </button>
          </div>
        </div>
      </section>
    </form>
  {/if}
</div>

<style>
  .layout {
    display: grid;
    grid-template-columns: minmax(280px, 360px) minmax(0, 1fr);
    gap: 14px;
    align-items: start;
  }
  .picker {
    display: flex;
    flex-direction: column;
    max-height: calc(100vh - 170px);
    position: sticky;
    top: 20px;
  }
  .picker-tools {
    padding: 12px 14px;
    display: flex;
    flex-direction: column;
    gap: 10px;
    border-bottom: 1px solid var(--border);
  }
  .wrap {
    flex-wrap: wrap;
  }
  .labels {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  .agents {
    list-style: none;
    margin: 0;
    padding: 6px;
    overflow: auto;
    flex: 1;
    min-height: 120px;
  }
  .pad {
    padding: 8px;
  }
  .agent {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 8px 10px;
    border-radius: 8px;
    cursor: pointer;
  }
  .agent:hover {
    background: var(--surface-2);
  }
  .agent.on {
    background: var(--accent-soft);
  }
  .name {
    flex: 1;
    display: flex;
    flex-direction: column;
    min-width: 0;
  }
  .aid {
    font-weight: 600;
  }
  .form {
    display: flex;
    flex-direction: column;
    gap: 16px;
  }
  .grid2 {
    display: grid;
    grid-template-columns: 200px minmax(0, 1fr);
    gap: 14px;
  }
  .disclosure {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    width: fit-content;
    border: none;
    background: none;
    color: var(--text-2);
    font: inherit;
    font-weight: 600;
    font-size: 13px;
    padding: 0;
    cursor: pointer;
  }
  .advanced {
    display: flex;
    flex-direction: column;
    gap: 16px;
    padding: 14px;
    border-radius: var(--radius);
    background: var(--surface-2);
    border: 1px solid var(--border);
  }
  .env-row {
    display: grid;
    grid-template-columns: minmax(0, 0.8fr) minmax(0, 1.2fr) auto;
    gap: 8px;
  }
  .add {
    width: fit-content;
  }
  .submit {
    border-top: 1px solid var(--border);
    padding: 14px 18px;
    display: flex;
    flex-direction: column;
    gap: 10px;
    background: var(--surface);
    border-radius: 0 0 var(--radius-lg) var(--radius-lg);
  }
  .preview {
    padding: 8px 12px;
    border-radius: var(--radius-sm);
    background: var(--terminal-bg);
    color: var(--terminal-text);
  }
  .prompt {
    color: var(--accent);
  }
  .note {
    display: flex;
    gap: 8px;
    align-items: center;
    font-size: 13px;
    padding: 8px 12px;
    border-radius: var(--radius-sm);
  }
  .note.warn {
    color: var(--warning);
    background: var(--warning-soft);
  }
  .note.error {
    color: var(--danger);
    background: var(--danger-soft);
  }
  .actions {
    gap: 12px;
  }
  code {
    font-size: 11.5px;
  }
  @media (max-width: 1000px) {
    .layout {
      grid-template-columns: minmax(0, 1fr);
    }
    .picker {
      position: static;
      max-height: 420px;
    }
    .hint {
      display: none;
    }
  }
  @media (max-width: 600px) {
    .picker {
      max-height: none;
    }
    .agents {
      flex: auto;
      max-height: 36dvh;
    }
    .disclosure {
      min-height: 44px;
    }
    .grid2 {
      grid-template-columns: minmax(0, 1fr);
    }
    .env-row {
      grid-template-columns: minmax(0, 1fr) auto;
    }
    .env-row button {
      grid-column: 2;
      grid-row: 1 / 3;
      align-self: center;
    }
    .advanced .input {
      min-width: 0;
    }
    .actions {
      flex-wrap: wrap;
    }
  }
</style>
