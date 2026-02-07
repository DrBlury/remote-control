<script lang="ts">
  export let tone: 'info' | 'error' = 'info';
</script>

<div class={`alert ${tone}`}>
  <slot />
</div>

<style>
  .alert {
    border-radius: 10px;
    padding: 0.6rem 0.75rem;
    border: 1px solid;
    font-size: 0.9rem;
  }

  .alert.info {
    background: #eef5ff;
    border-color: #b8d2f6;
    color: #163d74;
  }

  .alert.error {
    background: #ffe7e2;
    border-color: #f1b8ad;
    color: #7d1e10;
  }
</style>
