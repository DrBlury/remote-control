<script lang="ts">
  import { copyText } from '../lib/format';
  import Icon from './Icon.svelte';

  let { text, label = 'Copy' }: { text: string; label?: string } = $props();
  let copied = $state(false);

  async function copy(e: MouseEvent) {
    e.stopPropagation();
    if (await copyText(text)) {
      copied = true;
      setTimeout(() => (copied = false), 1400);
    }
  }
</script>

<button class="btn sm ghost icon" title={copied ? 'Copied' : label} aria-label={label} onclick={copy}>
  <Icon name={copied ? 'check' : 'copy'} size={14} />
</button>
