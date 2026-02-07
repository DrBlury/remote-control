<script lang="ts">
  export let disabled = false;
  export let variant: 'default' | 'outline' = 'default';
</script>

<button class={`btn ${variant}`} {disabled} on:click on:focus on:blur>
  <slot />
</button>

<style>
  .btn {
    border-radius: 999px;
    padding: 0.45rem 0.95rem;
    font-size: 0.9rem;
    border: 1px solid transparent;
    cursor: pointer;
    transition: transform 120ms ease, background 120ms ease;
  }

  .btn:disabled {
    opacity: 0.6;
    cursor: not-allowed;
  }

  .btn.default {
    background: #2f2a22;
    color: #fff;
  }

  .btn.outline {
    background: #fff;
    border-color: #bca98c;
    color: #2f2a22;
  }

  .btn:not(:disabled):hover {
    transform: translateY(-1px);
  }
</style>
