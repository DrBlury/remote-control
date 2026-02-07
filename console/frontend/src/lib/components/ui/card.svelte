<script lang="ts">
  export let title = '';
</script>

<section class="card">
  <h2>{title}</h2>
  <slot />
</section>

<style>
  .card {
    border: 1px solid #d7d4ca;
    border-radius: 14px;
    padding: 1rem;
    background: #fffaf0;
    box-shadow: 0 8px 30px rgba(58, 51, 40, 0.06);
  }

  h2 {
    margin: 0 0 0.75rem;
    font-size: 1rem;
    letter-spacing: 0.02em;
    text-transform: uppercase;
    color: #5a4632;
  }
</style>
