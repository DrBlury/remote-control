<script lang="ts">
  let { labels, max = 4 }: { labels: Record<string, string>; max?: number } = $props();
  const entries = $derived(Object.entries(labels ?? {}).sort(([a], [b]) => a.localeCompare(b)));
</script>

{#if entries.length === 0}
  <span class="muted small">—</span>
{:else}
  <span class="labels">
    {#each entries.slice(0, max) as [key, value] (key)}
      <span class="chip">{key}{value ? `=${value}` : ''}</span>
    {/each}
    {#if entries.length > max}
      <span class="chip" title={entries.slice(max).map(([k, v]) => `${k}=${v}`).join(', ')}>+{entries.length - max}</span>
    {/if}
  </span>
{/if}

<style>
  .labels {
    display: inline-flex;
    flex-wrap: wrap;
    gap: 4px;
  }
</style>
