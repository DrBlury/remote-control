<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from './Icon.svelte';

  let {
    icon = 'layers',
    title,
    children,
  }: { icon?: string; title: string; children?: Snippet } = $props();
</script>

<div class="empty">
  <div class="icon"><Icon name={icon} size={20} /></div>
  <div class="title">{title}</div>
  {#if children}<div class="body">{@render children()}</div>{/if}
</div>

<style>
  .empty {
    display: flex;
    flex-direction: column;
    align-items: center;
    text-align: center;
    gap: 8px;
    padding: 42px 20px;
    color: var(--muted);
  }
  .icon {
    width: 42px;
    height: 42px;
    display: grid;
    place-items: center;
    border-radius: 12px;
    background: var(--surface-2);
    border: 1px solid var(--border);
    color: var(--text-2);
  }
  .title {
    color: var(--text);
    font-weight: 600;
  }
  .body {
    max-width: 420px;
    font-size: 13px;
  }
</style>
