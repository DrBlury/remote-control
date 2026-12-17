<script lang="ts">
  import Empty from '../components/Empty.svelte';
  let { params: _params }: { params: Record<string, string> } = $props();
</script>

<div class="page">
  <div class="card">
    <Empty icon="alert" title="Page not found">
      <a href="#/">Back to the overview</a>
    </Empty>
  </div>
</div>
