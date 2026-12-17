<script lang="ts">
  import { statusLabel } from '../lib/format';

  let { status, size = 'md' }: { status: string; size?: 'sm' | 'md' } = $props();

  const tone: Record<string, string> = {
    online: 'success',
    succeeded: 'success',
    stale: 'warning',
    offline: 'neutral',
    pending: 'neutral',
    assigned: 'info',
    running: 'info',
    failed: 'danger',
    timed_out: 'orange',
    cancelled: 'neutral',
  };
</script>

<span class={['badge', tone[status] ?? 'neutral', size]}>
  {statusLabel(status)}
</span>

<style>
  .badge {
    display: inline-flex;
    align-items: center;
    height: 22px;
    padding: 0 7px;
    border-radius: 4px;
    font-size: 12px;
    font-weight: 600;
    text-transform: capitalize;
    white-space: nowrap;
  }
  .badge.sm {
    height: 20px;
    font-size: 11.5px;
    padding: 0 6px;
  }
  .success {
    background: var(--success-soft);
    color: var(--success);
  }
  .warning {
    background: var(--warning-soft);
    color: var(--warning);
  }
  .danger {
    background: var(--danger-soft);
    color: var(--danger);
  }
  .info {
    background: var(--info-soft);
    color: var(--info);
  }
  .orange {
    background: var(--orange-soft);
    color: var(--orange);
  }
  .neutral {
    background: var(--neutral-soft);
    color: var(--neutral);
  }
</style>
