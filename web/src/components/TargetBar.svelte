<script lang="ts">
  import type { TargetStatus } from '../lib/types';

  let { counts, total }: { counts: Partial<Record<TargetStatus, number>>; total: number } = $props();

  const order: [TargetStatus, string][] = [
    ['succeeded', 'var(--success)'],
    ['failed', 'var(--danger)'],
    ['timed_out', 'var(--orange)'],
    ['cancelled', 'var(--neutral)'],
    ['running', 'var(--info)'],
    ['assigned', 'var(--info)'],
    ['pending', 'var(--surface-3)'],
  ];
  const done = $derived(
    (counts.succeeded ?? 0) + (counts.failed ?? 0) + (counts.timed_out ?? 0) + (counts.cancelled ?? 0),
  );
  const title = $derived(
    order
      .filter(([s]) => (counts[s] ?? 0) > 0)
      .map(([s]) => `${counts[s]} ${s.replace('_', ' ')}`)
      .join(', '),
  );
</script>

<div class="wrap" {title}>
  <div class="bar">
    {#each order as [status, color] (status)}
      {#if (counts[status] ?? 0) > 0}
        <span
          class={['seg', { active: status === 'running' || status === 'assigned' }]}
          style:width="{((counts[status] ?? 0) / Math.max(total, 1)) * 100}%"
          style:background={color}
        ></span>
      {/if}
    {/each}
  </div>
  <span class="label">{done}/{total}</span>
</div>

<style>
  .wrap {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 110px;
  }
  .bar {
    flex: 1;
    display: flex;
    height: 6px;
    border-radius: 999px;
    overflow: hidden;
    background: var(--surface-3);
    gap: 1px;
  }
  .seg {
    height: 100%;
  }
  .seg.active {
    animation: glow 1.6s ease-in-out infinite;
  }
  @keyframes glow {
    50% {
      opacity: 0.55;
    }
  }
  .label {
    font-size: 12px;
    color: var(--muted);
    font-variant-numeric: tabular-nums;
    min-width: 34px;
    text-align: right;
  }
</style>
