<script lang="ts">
  import type { Snippet } from 'svelte';
  import { api, ApiError } from '../lib/api';
  import { auth, saveToken } from '../lib/session.svelte';
  import Icon from '../components/Icon.svelte';

  let { themeButton }: { themeButton: Snippet } = $props();
  let token = $state('');
  let remember = $state(false);
  let reveal = $state(false);
  let busy = $state(false);
  let error = $state(auth.expiredMessage);

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    const value = token.trim().replace(/^bearer\s+/i, '');
    if (!value) {
      error = 'Enter an operator token.';
      return;
    }
    busy = true;
    error = '';
    try {
      const session = await api.session(value);
      saveToken(value, remember);
      auth.expiredMessage = '';
      auth.session = session;
    } catch (err) {
      error =
        err instanceof ApiError && err.status === 401
          ? 'That token was not accepted by the control plane.'
          : err instanceof Error
            ? err.message
            : 'Sign-in failed.';
    } finally {
      busy = false;
    }
  }
</script>

<main class="login">
  <div class="access">
    <header>
      <div class="brand">
        <img src="/mark.svg" width="32" height="32" alt="" />
        Remote Controller
      </div>
      {@render themeButton()}
    </header>

    <form onsubmit={submit}>
      <h1>Sign in</h1>
      <p class="muted">Enter your token to access the operator console.</p>

      <label class="field-label" for="operator-token">Operator token</label>
      <div class="token">
        <input
          id="operator-token"
          class="input"
          type={reveal ? 'text' : 'password'}
          autocomplete="current-password"
          placeholder="Paste your token"
          bind:value={token}
          disabled={busy}
          aria-invalid={Boolean(error)}
          aria-describedby={error ? 'token-error' : undefined}
        />
        <button type="button" class="btn ghost icon" title={reveal ? 'Hide token' : 'Show token'} aria-label={reveal ? 'Hide token' : 'Show token'} onclick={() => (reveal = !reveal)}>
          <Icon name={reveal ? 'eyeOff' : 'eye'} size={18} />
        </button>
      </div>
      {#if error}
        <div class="error" id="token-error" role="alert"><Icon name="alert" size={15} /> {error}</div>
      {/if}

      <label class="remember">
        <input class="checkbox" type="checkbox" bind:checked={remember} />
        Keep me signed in on this device
      </label>

      <button class="btn primary submit" type="submit" disabled={busy}>
        {#if busy}Signing in…{:else}Sign in <Icon name="arrowUp" size={17} />{/if}
      </button>

      <details>
        <summary><Icon name="key" size={15} /> Which token can I use? <Icon name="chevronDown" size={14} /></summary>
        <p>Use an OIDC access token or a static operator token configured in <code>OPERATOR_TOKENS_FILE</code> or <code>DEV_OPERATOR_TOKEN</code>.</p>
      </details>
    </form>
  </div>
  <div class="art" aria-hidden="true"></div>
</main>

<style>
  .login {
    display: grid;
    grid-template-columns: minmax(450px, 47%) 1fr;
    min-height: 100svh;
  }
  .art {
    background: #e85a32 url('/relay.webp') center / cover;
  }
  .access {
    display: grid;
    grid-template-rows: auto 1fr;
    padding: clamp(28px, 3.5vw, 64px);
    gap: 48px;
  }
  header, .brand, .remember, summary, .error {
    display: flex;
    align-items: center;
    gap: 10px;
  }
  header {
    justify-content: space-between;
  }
  .brand {
    font-weight: 650;
    font-size: 19px;
    letter-spacing: -0.04em;
  }
  form {
    place-self: center;
    width: min(390px, 100%);
    margin-bottom: 10vh;
  }
  h1 {
    font-size: clamp(34px, 3.2vw, 46px);
    font-weight: 650;
    letter-spacing: -0.05em;
  }
  p {
    margin: 8px 0 32px;
    font-size: 15px;
  }
  .field-label {
    font-size: 14px;
    color: var(--text);
  }
  .token {
    margin-top: 8px;
    position: relative;
  }
  .token .input {
    height: 46px;
    padding: 0 48px 0 14px;
    font-size: 16px;
    background: var(--surface);
  }
  .token .input[aria-invalid='true'] {
    border-color: var(--danger);
  }
  .token .btn {
    position: absolute;
    right: 6px;
    top: 50%;
    transform: translateY(-50%);
  }
  .remember, summary {
    color: var(--text-2);
    cursor: pointer;
    font-size: 13.5px;
  }
  .remember {
    margin: 10px 0 16px;
  }
  .remember, summary {
    min-height: 44px;
  }
  .error {
    color: var(--danger);
    margin-top: 10px;
    font-size: 13px;
  }
  .submit {
    width: 100%;
    height: 46px;
    font-size: 15px;
  }
  .submit :global(svg) {
    transform: rotate(90deg);
  }
  details {
    border-top: 1px solid var(--border);
    margin-top: 30px;
    padding-top: 20px;
  }
  summary {
    list-style: none;
    color: var(--muted);
  }
  summary::-webkit-details-marker {
    display: none;
  }
  summary:hover, details[open] summary {
    color: var(--text);
  }
  summary :global(svg:last-child) {
    margin-left: auto;
  }
  details[open] summary :global(svg:last-child) {
    transform: rotate(180deg);
  }
  details p {
    margin: 12px 0 0;
    color: var(--text-2);
    font-size: 13px;
    overflow-wrap: anywhere;
  }
  @media (max-width: 760px) {
    .login {
      grid-template-columns: minmax(0, 1fr);
      grid-template-rows: clamp(128px, 27svh, 275px) auto;
    }
    .art {
      grid-row: 1;
      background-position: center 32%;
    }
    .access {
      padding: 24px;
      gap: 36px;
      grid-template-columns: minmax(0, 1fr);
    }
    header, form {
      width: min(390px, 100%);
      justify-self: center;
    }
    form {
      align-self: start;
      margin: 0;
    }
    p {
      margin-bottom: 24px;
    }
  }
</style>
