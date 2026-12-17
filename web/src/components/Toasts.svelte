<script lang="ts">
  import { dismiss, toasts } from '../lib/toast.svelte';
  import Icon from './Icon.svelte';
</script>

<div class="toasts" aria-live="polite">
  {#each toasts as t (t.id)}
    <div class={['toast', t.kind]}>
      <Icon name={t.kind === 'error' ? 'alert' : t.kind === 'success' ? 'check' : 'activity'} />
      <span class="msg">{t.message}</span>
      <button class="btn sm ghost icon" aria-label="Dismiss" onclick={() => dismiss(t.id)}><Icon name="x" size={14} /></button>
    </div>
  {/each}
</div>

<style>
  .toasts {
    position: fixed;
    right: 20px;
    /* Panels docked bottom-right (uploads) push toasts above themselves. */
    bottom: calc(20px + var(--nav-height, 0px) + var(--toast-offset, 0px));
    transition: bottom 0.15s ease;
    display: flex;
    flex-direction: column;
    gap: 8px;
    z-index: 100;
    max-width: min(420px, calc(100vw - 40px));
  }
  .toast {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 10px 8px 10px 14px;
    border-radius: var(--radius);
    background: var(--surface-2);
    border: 1px solid var(--border-strong);
    box-shadow: var(--shadow);
    animation: slide 0.18s ease-out;
  }
  .msg {
    flex: 1;
  }
  .success {
    color: var(--success);
  }
  .error {
    color: var(--danger);
  }
  .info {
    color: var(--info);
  }
  .msg {
    color: var(--text);
  }
  @keyframes slide {
    from {
      transform: translateY(8px);
      opacity: 0;
    }
  }
</style>
