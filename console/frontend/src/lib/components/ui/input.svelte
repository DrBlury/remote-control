<script lang="ts">
  export let id = '';
  export let value = '';
  export let type = 'text';
  export let placeholder = '';
</script>

<input {id} bind:value {type} {placeholder} class="input" on:input on:change on:focus on:blur />

<style>
  .input {
    width: 100%;
    border-radius: 10px;
    border: 1px solid #ccb89b;
    padding: 0.5rem 0.65rem;
    font: inherit;
    box-sizing: border-box;
    background: #fff;
  }

  .input:focus {
    outline: 2px solid #decbac;
    outline-offset: 1px;
  }
</style>
