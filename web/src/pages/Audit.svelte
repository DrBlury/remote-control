<script lang="ts">
  import { untrack } from 'svelte';
  import { api } from '../lib/api';
  import { clock } from '../lib/now.svelte';
  import { can } from '../lib/session.svelte';
  import { navigate, route } from '../lib/router.svelte';
  import { dateTime, relativeTime, shortId } from '../lib/format';
  import type { AuditEvent, Page } from '../lib/types';
  import Icon from '../components/Icon.svelte';
  import Empty from '../components/Empty.svelte';
  import ErrorBanner from '../components/ErrorBanner.svelte';
  import Pagination from '../components/Pagination.svelte';

  let { params: _params }: { params: Record<string, string> } = $props();

  const PAGE_SIZE = 50;
  const page = $derived(Math.max(0, Number(route.query.get('page') ?? '0') || 0));

  let result = $state<Page<AuditEvent> | null>(null);
  let error = $state('');
  let loading = $state(false);
  let expanded = $state<Set<number>>(new Set());

  async function load() {
    if (!can('view_audit')) return;
    loading = true;
    try {
      result = await api.audit(page, PAGE_SIZE);
      error = '';
    } catch (err) {
      error = err instanceof Error ? err.message : 'Failed to load the audit log';
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void page;
    untrack(load);
  });

  function toggle(id: number) {
    const next = new Set(expanded);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    expanded = next;
  }

  function subjectHref(event: AuditEvent): string | null {
    if (!event.subject_id) return null;
    if (event.subject_type === 'command') return `#/commands/${event.subject_id}`;
    if (event.subject_type === 'agent') return `#/agents/${encodeURIComponent(event.subject_id)}`;
    return null;
  }

  function tone(action: string): string {
    if (action.includes('cancel') || action.includes('reset')) return 'warn';
    if (action.includes('denied') || action.includes('fail')) return 'danger';
    if (action.includes('create')) return 'accent';
    return 'neutral';
  }

  function metadataPreview(meta: Record<string, unknown>): string {
    const parts: string[] = [];
    for (const key of ['command', 'reason', 'transport', 'deduplicated']) {
      if (meta[key] !== undefined && meta[key] !== '') parts.push(`${key}: ${String(meta[key])}`);
    }
    if (Array.isArray(meta.agent_ids)) parts.push(`${meta.agent_ids.length} agent${meta.agent_ids.length === 1 ? '' : 's'}`);
    return parts.join(' · ');
  }
</script>

<div class="page">
  <div class="page-header">
    <div>
      <h1>Audit log</h1>
      <div class="subtitle">{#if result}{result.total} event{result.total === 1 ? '' : 's'}, newest first{:else}Loading events…{/if}</div>
    </div>
    <button class="btn" onclick={load} disabled={loading || !can('view_audit')}>
      <Icon name="refresh" size={14} /> Refresh
    </button>
  </div>

  {#if !can('view_audit')}
    <div class="card"><Empty icon="shield" title="Only administrators can view the audit log" /></div>
  {:else}
    {#if error}<ErrorBanner message={error} onretry={load} />{/if}

    <div class="card">
      {#if result === null}
        <div class="card-body"><div class="skeleton" style="height: 240px"></div></div>
      {:else if result.items.length === 0}
        <Empty icon="list" title="No audit events yet">Actions such as running or cancelling commands appear here.</Empty>
      {:else}
        <div class="table-wrap">
          <table class="table">
            <thead>
              <tr>
                <th style="width: 28px"></th>
                <th>When</th>
                <th>Actor</th>
                <th>Action</th>
                <th>Subject</th>
                <th>Details</th>
              </tr>
            </thead>
            <tbody>
              {#each result.items as event (event.id)}
                {@const href = subjectHref(event)}
                {@const open = expanded.has(event.id)}
                <tr class="row-click" onclick={() => toggle(event.id)}>
                  <td>
                    <button
                      class="btn icon ghost sm"
                      aria-label={open ? 'Hide details' : 'Show details'}
                      aria-expanded={open}
                      onclick={(e) => {
                        e.stopPropagation();
                        toggle(event.id);
                      }}
                    >
                      <Icon name={open ? 'chevronDown' : 'chevronRight'} size={14} />
                    </button>
                  </td>
                  <td class="when nowrap" title={dateTime(event.created_at)}>{relativeTime(event.created_at, clock.now)}</td>
                  <td class="who nowrap">
                    <span class="actor"><Icon name="user" size={13} /> {event.actor_id}</span>
                    {#if event.actor_type !== 'operator'}<span class="muted small"> ({event.actor_type})</span>{/if}
                  </td>
                  <td class="what"><span class="action {tone(event.action)}">{event.action}</span></td>
                  <td class="subject nowrap">
                    {#if event.subject_type}
                      <span class="muted small">{event.subject_type}</span>
                      {#if href}
                        <a {href} class="mono" onclick={(e) => e.stopPropagation()}>{event.subject_type === 'command' ? shortId(event.subject_id) : event.subject_id}</a>
                      {:else if event.subject_id}
                        <span class="mono">{event.subject_id}</span>
                      {/if}
                    {:else}
                      <span class="muted">—</span>
                    {/if}
                  </td>
                  <td class="details truncate muted small">{metadataPreview(event.metadata)}</td>
                </tr>
                {#if open}
                  <tr class="meta-row">
                    <td></td>
                    <td colspan="5">
                      <div class="meta-grid">
                        <span class="muted">Event</span><span class="mono">#{event.id}</span>
                        <span class="muted">Time</span><span>{dateTime(event.created_at)}</span>
                        {#if event.subject_id}<span class="muted">Subject id</span><span class="mono">{event.subject_id}</span>{/if}
                      </div>
                      <pre class="meta">{JSON.stringify(event.metadata, null, 2)}</pre>
                    </td>
                  </tr>
                {/if}
              {/each}
            </tbody>
          </table>
        </div>
        <Pagination
          {page}
          pageSize={PAGE_SIZE}
          total={result.total}
          onchange={(p) => navigate(`/audit${p ? `?page=${p}` : ''}`)}
        />
      {/if}
    </div>
  {/if}
</div>

<style>
  .row-click {
    cursor: pointer;
  }
  .nowrap {
    white-space: nowrap;
  }
  .actor {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-weight: 500;
  }
  .action {
    font-family: var(--font-mono);
    font-size: 12px;
    padding: 2px 8px;
    border-radius: 4px;
    background: var(--neutral-soft);
    color: var(--text-2);
    white-space: nowrap;
  }
  .action.accent {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .action.warn {
    background: var(--warning-soft);
    color: var(--warning);
  }
  .action.danger {
    background: var(--danger-soft);
    color: var(--danger);
  }
  .details {
    max-width: 420px;
  }
  .meta-row td {
    background: var(--surface-2);
  }
  .meta-grid {
    display: grid;
    grid-template-columns: max-content 1fr;
    gap: 4px 16px;
    font-size: 12.5px;
    margin-bottom: 10px;
  }
  .meta {
    margin: 0;
    padding: 12px;
    border-radius: var(--radius-sm);
    background: var(--terminal-bg);
    color: var(--terminal-text);
    font-family: var(--font-mono);
    font-size: 12px;
    max-height: 320px;
    overflow: auto;
    white-space: pre-wrap;
    word-break: break-word;
  }
  @container (max-width: 850px) {
    .row-click {
      grid-template-columns: minmax(0, 1fr) auto 44px;
      grid-template-areas: 'what when expand' 'who who expand' 'subject subject expand' 'details details details';
      gap: 5px 8px;
    }
    .row-click td:first-child { grid-area: expand; }
    .when {
      grid-area: when;
      font-size: 12px;
      color: var(--muted);
    }
    .who { grid-area: who; }
    .what { grid-area: what; }
    .subject { grid-area: subject; }
    .subject a {
      display: inline-flex;
      align-items: center;
      min-height: 40px;
      max-width: 100%;
      margin-block: -6px;
    }
    .details {
      grid-area: details;
      max-width: none;
    }
    .action {
      display: inline-block;
      white-space: normal;
    }
    .meta-row {
      grid-template-columns: minmax(0, 1fr);
      background: var(--surface-2);
    }
    .meta-row td:first-child {
      display: none;
    }
    .meta-grid {
      grid-template-columns: max-content minmax(0, 1fr);
    }
  }
</style>
