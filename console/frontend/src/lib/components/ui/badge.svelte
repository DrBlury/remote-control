<script lang="ts">
  export let tone: 'neutral' | 'good' | 'warn' | 'bad' = 'neutral';
</script>

<span class={`badge ${tone}`}><slot /></span>

<style>
  .badge {
    display: inline-block;
    border-radius: 999px;
    padding: 0.15rem 0.55rem;
    font-size: 0.72rem;
    letter-spacing: 0.03em;
    border: 1px solid transparent;
  }

  .badge.neutral {
    background: #efebe3;
    border-color: #d8d0c1;
    color: #4a4136;
  }

  .badge.good {
    background: #e3f4e8;
    border-color: #b8e0c4;
    color: #235634;
  }

  .badge.warn {
    background: #fff0d9;
    border-color: #f1d4a8;
    color: #714b16;
  }

  .badge.bad {
    background: #ffe5df;
    border-color: #f2beb4;
    color: #7a1f11;
  }
</style>
