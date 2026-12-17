<script lang="ts">
  import Icon from './Icon.svelte';

  let {
    page,
    pageSize,
    total,
    onchange,
  }: { page: number; pageSize: number; total: number; onchange: (page: number) => void } = $props();

  const first = $derived(total === 0 ? 0 : page * pageSize + 1);
  const last = $derived(Math.min(total, (page + 1) * pageSize));
  const pages = $derived(Math.max(1, Math.ceil(total / pageSize)));
</script>

<div class="pagination">
  <span class="muted small">{first}–{last} of {total}</span>
  <button class="btn sm icon" aria-label="Previous page" disabled={page === 0} onclick={() => onchange(page - 1)}>
    <Icon name="chevronLeft" size={14} />
  </button>
  <span class="small">Page {page + 1} / {pages}</span>
  <button class="btn sm icon" aria-label="Next page" disabled={page + 1 >= pages} onclick={() => onchange(page + 1)}>
    <Icon name="chevronRight" size={14} />
  </button>
</div>

<style>
  .pagination {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 10px;
    padding: 12px 16px;
    border-top: 1px solid var(--border);
  }
</style>
