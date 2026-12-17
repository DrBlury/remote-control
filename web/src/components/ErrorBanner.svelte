<script lang="ts">
  import Icon from './Icon.svelte';
  let { message, onretry }: { message: string; onretry?: () => void } = $props();
</script>

<div class="banner" role="alert">
  <Icon name="alert" />
  <span class="text">{message}</span>
  {#if onretry}
    <button class="btn sm ghost" onclick={onretry}>Retry</button>
  {/if}
</div>

<style>
  .banner {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 10px 14px;
    border-radius: var(--radius);
    background: var(--danger-soft);
    color: var(--danger);
    border: 1px solid color-mix(in srgb, var(--danger) 30%, transparent);
  }
  .text {
    flex: 1;
  }
</style>
