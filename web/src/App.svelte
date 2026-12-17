<script lang="ts">
  import { untrack } from 'svelte';
  import { api, ApiError } from './lib/api';
  import { auth, signOut } from './lib/session.svelte';
  import { live, startLive, stopLive } from './lib/live.svelte';
  import { match, route } from './lib/router.svelte';
  import Icon from './components/Icon.svelte';
  import Toasts from './components/Toasts.svelte';
  import Login from './pages/Login.svelte';
  import Overview from './pages/Overview.svelte';
  import Agents from './pages/Agents.svelte';
  import AgentDetail from './pages/AgentDetail.svelte';
  import Commands from './pages/Commands.svelte';
  import CommandDetail from './pages/CommandDetail.svelte';
  import RunCommand from './pages/RunCommand.svelte';
  import Audit from './pages/Audit.svelte';
  import NotFound from './pages/NotFound.svelte';

  let booting = $state(true);
  let theme = $state(document.documentElement.dataset.theme === 'light' ? 'light' : 'dark');

  // Validate a stored token on load.
  $effect(() => {
    untrack(async () => {
      if (auth.token && !auth.session) {
        try {
          auth.session = await api.session();
        } catch (err) {
          if (err instanceof ApiError && err.status === 401) signOut('Your session expired. Please sign in again.');
          else if (err instanceof ApiError) auth.expiredMessage = err.message;
        }
      }
      booting = false;
    });
  });

  // Keep the live event stream open while signed in.
  $effect(() => {
    if (auth.session) {
      untrack(startLive);
      return () => stopLive();
    }
  });

  const signedIn = $derived(Boolean(auth.token && auth.session));

  const page = $derived.by(() => {
    const path = route.path;
    let params: Record<string, string> | null;
    if (path === '/' || path === '') return { component: Overview, params: {}, nav: 'overview' };
    if (path === '/agents') return { component: Agents, params: {}, nav: 'agents' };
    if ((params = match('/agents/:id', path))) return { component: AgentDetail, params, nav: 'agents' };
    if ((params = match('/agents/:id/:tab', path))) return { component: AgentDetail, params, nav: 'agents' };
    if (path === '/commands') return { component: Commands, params: {}, nav: 'commands' };
    if ((params = match('/commands/:id', path))) return { component: CommandDetail, params, nav: 'commands' };
    if (path === '/run') return { component: RunCommand, params: {}, nav: 'run' };
    if (path === '/audit') return { component: Audit, params: {}, nav: 'audit' };
    return { component: NotFound, params: {}, nav: '' };
  });

  let shell: HTMLDivElement | undefined = $state();
  $effect(() => {
    if (route.path && shell) {
      shell.scrollTo(0, 0);
      window.scrollTo(0, 0);
    }
  });

  const nav = $derived(
    [
      { id: 'overview', href: '#/', label: 'Overview', icon: 'overview', show: true },
      { id: 'agents', href: '#/agents', label: 'Agents', icon: 'server', show: true },
      { id: 'commands', href: '#/commands', label: 'Commands', icon: 'list', show: true },
      { id: 'audit', href: '#/audit', label: 'Audit log', icon: 'shield', show: auth.session?.permissions.view_audit ?? false },
    ].filter((item) => item.show),
  );

  function toggleTheme() {
    theme = theme === 'dark' ? 'light' : 'dark';
    document.documentElement.dataset.theme = theme;
    localStorage.setItem('rc.theme', theme);
  }

  const liveLabel: Record<string, string> = {
    live: 'Live',
    connecting: 'Connecting',
    reconnecting: 'Reconnecting',
    offline: 'Offline',
  };
</script>

{#snippet themeButton()}
  {@const label = theme === 'dark' ? 'Light theme' : 'Dark theme'}
  <button class="btn ghost icon" title={label} aria-label={label} onclick={toggleTheme}>
    <Icon name={theme === 'dark' ? 'sun' : 'moon'} size={17} />
  </button>
{/snippet}

{#if booting}
  <div class="boot"><img src="/mark.svg" width="40" height="40" alt="Loading Remote Controller" /></div>
{:else if !signedIn}
  <Login {themeButton} />
{:else}
  <div class="shell" bind:this={shell}>
    <aside class="sidebar">
      <a class="brand" href="#/">
        <img src="/mark.svg" width="28" height="28" alt="" />
        Remote Controller
      </a>

      {#if auth.session?.permissions.run_commands}
        <a class="btn run" aria-current={page.nav === 'run' ? 'page' : undefined} href="#/run">
          <Icon name="terminal" size={16} /> Run command
        </a>
      {/if}

      <nav aria-label="Main">
        {#each nav as item (item.id)}
          <a class="nav-item" aria-current={page.nav === item.id ? 'page' : undefined} href={item.href}>
            <Icon name={item.icon} size={17} />
            {item.label}
          </a>
        {/each}
      </nav>

      <div class="feed" title="Live updates from the control plane">
        Updates <span class={live.state}>{liveLabel[live.state]}</span>
      </div>
      <div class="operator">
        <div class="who">
          <div class="id truncate" title={auth.session?.operator_id}>{auth.session?.display_name || auth.session?.operator_id}</div>
          <div class="roles truncate">{auth.session?.roles.join(', ')}</div>
        </div>
        {@render themeButton()}
        <button class="btn ghost icon" title="Sign out" aria-label="Sign out" onclick={() => signOut()}>
          <Icon name="logout" size={16} />
        </button>
      </div>
    </aside>

    <main class="main">
      {#key route.path}
        <page.component params={page.params} />
      {/key}
    </main>
  </div>
{/if}

<Toasts />

<style>
  .boot {
    height: 100vh;
    display: grid;
    place-items: center;
  }
  .shell {
    display: grid;
    grid-template-columns: var(--sidebar-width) minmax(0, 1fr);
    min-height: 100vh;
  }
  .sidebar {
    position: sticky;
    top: 0;
    height: 100dvh;
    overflow: auto;
    display: flex;
    flex-direction: column;
    padding: 28px 16px 18px;
    border-right: 1px solid var(--border);
    background: var(--bg-elev);
  }
  .brand, .nav-item, .operator, .feed {
    display: flex;
    align-items: center;
  }
  .brand {
    gap: 10px;
    padding: 0 6px;
    font-weight: 650;
    font-size: 16px;
    letter-spacing: -0.035em;
    color: var(--text);
    text-decoration: none;
    margin-bottom: 32px;
  }
  .run {
    flex: none;
    justify-content: flex-start;
    gap: 10px;
    height: 38px;
    padding: 0 12px;
    margin-bottom: 18px;
  }
  .run :global(svg) {
    color: var(--accent);
  }
  nav {
    display: flex;
    flex-direction: column;
    gap: 4px;
    padding-bottom: 24px;
  }
  .nav-item {
    gap: 12px;
    height: 38px;
    padding: 0 12px;
    border-radius: var(--radius-sm);
    color: var(--text-2);
    font-weight: 500;
    text-decoration: none;
  }
  .nav-item:hover {
    background: var(--surface-2);
    color: var(--text);
  }
  .nav-item[aria-current], .run[aria-current] {
    background: var(--accent-soft);
    color: var(--accent);
  }
  .feed {
    margin-top: auto;
    justify-content: space-between;
    padding: 10px 6px;
    font-size: 12px;
    color: var(--muted);
  }
  .live {
    color: var(--success);
  }
  .reconnecting, .connecting {
    color: var(--warning);
  }
  .operator {
    border-top: 1px solid var(--border);
    padding: 16px 0 0 6px;
  }
  .who {
    flex: 1;
    min-width: 0;
  }
  .id {
    font-weight: 600;
    font-size: 13px;
  }
  .roles {
    font-size: 12px;
    color: var(--muted);
  }
  @media (max-width: 900px) {
    .shell {
      /* Keep the scrollport above the fixed tabs, including in landscape. */
      min-height: 0;
      height: calc(100dvh - var(--nav-height));
      overflow-y: auto;
      grid-template-columns: minmax(0, 1fr);
      grid-template-rows: auto 1fr;
    }
    .sidebar {
      position: static;
      height: auto;
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      align-items: center;
      gap: 0 8px;
      overflow: visible;
      border-right: none;
      border-bottom: 1px solid var(--border);
      padding: 8px 16px 2px;
    }
    .brand, .run {
      margin: 0;
      padding: 0;
    }
    .brand, .run {
      min-height: 44px;
    }
    .run {
      padding: 0 10px;
      gap: 6px;
      font-size: 13px;
      grid-column: 2;
      grid-row: 1;
    }
    .operator {
      grid-column: 1;
      grid-row: 2;
      padding: 0;
      border: none;
    }
    .who {
      flex: 0 1 auto;
      margin-right: 8px;
    }
    .id {
      font-weight: 500;
      color: var(--text-2);
    }
    .roles {
      display: none;
    }
    .feed {
      grid-column: 2;
      grid-row: 2;
      justify-content: end;
      gap: 8px;
      padding: 0;
      margin: 0;
    }
    nav {
      position: fixed;
      inset: auto 0 0;
      z-index: 30;
      background: var(--bg-elev);
      border-top: 1px solid var(--border);
      flex-direction: row;
      justify-content: space-between;
      padding: 0 4px env(safe-area-inset-bottom);
      gap: 0;
    }
    .nav-item {
      flex: 1;
      flex-direction: column;
      height: 58px;
      justify-content: center;
      gap: 4px;
      padding: 0;
      font-size: 12px;
      border-radius: 0;
      border-top: 2px solid transparent;
    }
    .nav-item[aria-current] {
      background: none;
      border-color: var(--action);
    }
  }
  @media (max-width: 510px) {
    .run :global(svg) {
      display: none;
    }
    .brand {
      font-size: 15px;
      gap: 7px;
    }
  }
  @media (max-width: 365px) {
    .nav-item {
      font-size: 11px;
    }
    .brand {
      font-size: 14px;
    }
  }
</style>
