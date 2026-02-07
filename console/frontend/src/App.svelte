<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import Alert from './lib/components/ui/alert.svelte';
  import Badge from './lib/components/ui/badge.svelte';
  import Button from './lib/components/ui/button.svelte';
  import Input from './lib/components/ui/input.svelte';
  import Panel from './lib/components/ui/panel.svelte';
  import {
    createCommand,
    getCommand,
    health,
    listAgents,
    listAuditEvents,
    listCommands,
    readCommandOutput,
    setToken,
  } from './lib/api/client';
  import type { Agent, AuditEvent, Command, CreateCommandInput, OutputChunk } from './lib/types/models';

  type Tab = 'agents' | 'commands' | 'audit';

  let tab: Tab = 'agents';
  const tabs: Tab[] = ['agents', 'commands', 'audit'];

  let bearerToken = 'dev-token';
  let connected = false;
  let connectionError = '';

  let agents: Agent[] = [];
  let agentsLoading = false;
  let agentsError = '';

  let commands: Command[] = [];
  let commandsLoading = false;
  let commandsError = '';

  let auditEvents: AuditEvent[] = [];
  let auditLoading = false;
  let auditError = '';

  let selectedCommandID = '';
  let selectedCommand: Command | null = null;
  let selectedTargetID = '';
  let outputChunks: OutputChunk[] = [];
  let outputError = '';
  let nextSeq = 0;

  let form: CreateCommandInput = {
    idempotency_key: '',
    executable: '/bin/echo',
    args: ['hello'],
    shell: false,
    shell_command: '',
    timeout_seconds: 30,
    working_dir: '',
    environment: {},
    agent_ids: [],
  };

  let heartbeatInterval: number | null = null;
  let outputInterval: number | null = null;

  onMount(async () => {
    await applyToken();
    await refreshAll();
    heartbeatInterval = window.setInterval(checkConnection, 3000);
  });

  onDestroy(() => {
    if (heartbeatInterval) window.clearInterval(heartbeatInterval);
    stopOutputPolling();
  });

  async function applyToken(): Promise<void> {
    await setToken(bearerToken);
    await checkConnection();
  }

  async function checkConnection(): Promise<void> {
    try {
      await health();
      connected = true;
      connectionError = '';
    } catch (error) {
      connected = false;
      connectionError = errorMessage(error);
    }
  }

  async function refreshAll(): Promise<void> {
    await Promise.all([refreshAgents(), refreshCommands(), refreshAudit()]);
  }

  async function refreshAgents(): Promise<void> {
    agentsLoading = true;
    agentsError = '';
    try {
      agents = await listAgents();
      if (form.agent_ids.length === 0) {
        form.agent_ids = agents.slice(0, 1).map((item) => item.id);
      }
    } catch (error) {
      agentsError = errorMessage(error);
    } finally {
      agentsLoading = false;
    }
  }

  async function refreshCommands(): Promise<void> {
    commandsLoading = true;
    commandsError = '';
    try {
      commands = await listCommands();
      if (selectedCommandID) {
        selectedCommand = await getCommand(selectedCommandID);
      }
    } catch (error) {
      commandsError = errorMessage(error);
    } finally {
      commandsLoading = false;
    }
  }

  async function refreshAudit(): Promise<void> {
    auditLoading = true;
    auditError = '';
    try {
      auditEvents = await listAuditEvents();
    } catch (error) {
      auditError = errorMessage(error);
    } finally {
      auditLoading = false;
    }
  }

  function toggleAgentSelection(agentID: string): void {
    if (form.agent_ids.includes(agentID)) {
      form.agent_ids = form.agent_ids.filter((id) => id !== agentID);
      return;
    }
    form.agent_ids = [...form.agent_ids, agentID];
  }

  async function submitCommand(): Promise<void> {
    commandsError = '';
    if (!form.idempotency_key.trim()) {
      form.idempotency_key = crypto.randomUUID();
    }

    try {
      const created = await createCommand({
        ...form,
        args: form.args,
      });
      selectedCommandID = created.id;
      selectedCommand = created;
      commands = [created, ...commands.filter((item) => item.id !== created.id)];
      if (created.targets.length > 0) {
        selectedTargetID = created.targets[0].id;
        outputChunks = [];
        nextSeq = 0;
        startOutputPolling();
      }
      tab = 'commands';
    } catch (error) {
      commandsError = errorMessage(error);
    }
  }

  async function openCommand(commandID: string): Promise<void> {
    selectedCommandID = commandID;
    outputChunks = [];
    nextSeq = 0;
    outputError = '';

    try {
      selectedCommand = await getCommand(commandID);
      selectedTargetID = selectedCommand.targets[0]?.id ?? '';
      startOutputPolling();
    } catch (error) {
      commandsError = errorMessage(error);
    }
  }

  function startOutputPolling(): void {
    stopOutputPolling();
    if (!selectedTargetID) {
      return;
    }
    outputInterval = window.setInterval(pollOutput, 1200);
    void pollOutput();
  }

  function stopOutputPolling(): void {
    if (outputInterval) {
      window.clearInterval(outputInterval);
      outputInterval = null;
    }
  }

  async function pollOutput(): Promise<void> {
    if (!selectedTargetID) return;
    try {
      const chunks = await readCommandOutput(selectedTargetID, nextSeq);
      for (const chunk of chunks) {
        outputChunks = [...outputChunks, chunk];
        nextSeq = Math.max(nextSeq, chunk.seq + 1);
      }
      if (selectedCommandID) {
        selectedCommand = await getCommand(selectedCommandID);
      }
      outputError = '';
    } catch (error) {
      outputError = errorMessage(error);
    }
  }

  function statusTone(status: string): 'neutral' | 'good' | 'warn' | 'bad' {
    if (status.includes('SUCCEEDED') || status.includes('ONLINE') || status.includes('READY')) return 'good';
    if (status.includes('FAILED') || status.includes('CANCELLED') || status.includes('OFFLINE')) return 'bad';
    if (status.includes('RUNNING') || status.includes('ASSIGNED') || status.includes('PENDING')) return 'warn';
    return 'neutral';
  }

  function errorMessage(error: unknown): string {
    if (error instanceof Error) return error.message;
    return String(error);
  }
</script>

<main>
  <header>
    <h1>Remote Controller</h1>
    <p>Operator Console</p>

    <div class="auth-row">
      <Input bind:value={bearerToken} placeholder="Bearer token" />
      <Button on:click={applyToken} variant="outline">Apply Token</Button>
      <Badge tone={connected ? 'good' : 'bad'}>{connected ? 'CONNECTED' : 'DISCONNECTED'}</Badge>
    </div>
    {#if connectionError}
      <Alert tone="error">{connectionError}</Alert>
    {/if}
  </header>

  <nav>
    {#each tabs as value}
      <Button variant={tab === value ? 'default' : 'outline'} on:click={() => (tab = value)}>{value}</Button>
    {/each}
  </nav>

  {#if tab === 'agents'}
    <Panel>
      <div class="panel-header">
        <h2>Agents</h2>
        <Button variant="outline" on:click={refreshAgents} disabled={agentsLoading}>Refresh</Button>
      </div>
      {#if agentsError}
        <Alert tone="error">{agentsError}</Alert>
      {/if}
      {#if agentsLoading}
        <p>Loading agents...</p>
      {:else if agents.length === 0}
        <p>No agents found.</p>
      {:else}
        <table>
          <thead>
            <tr>
              <th>ID</th>
              <th>Host</th>
              <th>OS</th>
              <th>Status</th>
              <th>Last Seen</th>
            </tr>
          </thead>
          <tbody>
            {#each agents as agent}
              <tr>
                <td>{agent.id}</td>
                <td>{agent.hostname}</td>
                <td>{agent.os}/{agent.arch}</td>
                <td><Badge tone={statusTone(agent.status)}>{agent.status}</Badge></td>
                <td>{agent.last_seen_rfc || '-'}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      {/if}
    </Panel>
  {/if}

  {#if tab === 'commands'}
    <div class="grid">
      <Panel>
        <div class="panel-header">
          <h2>Create Command</h2>
          <Button variant="outline" on:click={refreshCommands} disabled={commandsLoading}>Refresh</Button>
        </div>
        {#if commandsError}
          <Alert tone="error">{commandsError}</Alert>
        {/if}

        <label for="idempotency-key">Idempotency Key</label>
        <Input id="idempotency-key" bind:value={form.idempotency_key} placeholder="auto-generated if empty" />

        <label for="executable">Executable</label>
        <Input id="executable" bind:value={form.executable} placeholder="/bin/echo" />

        <label for="args">Args (space separated)</label>
        <Input id="args" value={form.args.join(' ')} on:input={(event) => (form.args = (event.currentTarget as HTMLInputElement).value.trim().split(/\s+/).filter(Boolean))} />

        <label for="timeout-seconds">Timeout Seconds</label>
        <Input id="timeout-seconds" type="number" value={String(form.timeout_seconds)} on:input={(event) => (form.timeout_seconds = Number((event.currentTarget as HTMLInputElement).value) || 30)} />

        <p class="label">Targets</p>
        <div class="targets">
          {#each agents as agent}
            <button class:selected={form.agent_ids.includes(agent.id)} on:click={() => toggleAgentSelection(agent.id)}>{agent.id}</button>
          {/each}
        </div>

        <Button on:click={submitCommand} disabled={form.agent_ids.length === 0}>Submit</Button>
      </Panel>

      <Panel>
        <h2>Commands</h2>
        {#if commandsLoading}
          <p>Loading commands...</p>
        {:else if commands.length === 0}
          <p>No commands yet.</p>
        {:else}
          <ul class="list">
            {#each commands as command}
              <li>
                <button on:click={() => openCommand(command.id)}>
                  <span>{command.id}</span>
                  <Badge tone={statusTone(command.status)}>{command.status}</Badge>
                </button>
              </li>
            {/each}
          </ul>
        {/if}
      </Panel>
    </div>

    {#if selectedCommand}
      <Panel>
        <div class="panel-header">
          <h2>Command Detail</h2>
          <Badge tone={statusTone(selectedCommand.status)}>{selectedCommand.status}</Badge>
        </div>
        <p><strong>ID:</strong> {selectedCommand.id}</p>
        <p><strong>Created:</strong> {selectedCommand.created_at}</p>

        <div class="targets">
          {#each selectedCommand.targets as target}
            <button class:selected={selectedTargetID === target.id} on:click={() => { selectedTargetID = target.id; outputChunks = []; nextSeq = 0; startOutputPolling(); }}>
              {target.agent_id} ({target.status})
            </button>
          {/each}
        </div>

        {#if outputError}
          <Alert tone="error">{outputError}</Alert>
        {/if}

        <pre class="output">{outputChunks.map((chunk) => `[${chunk.stream}] ${chunk.payload}`).join('')}</pre>
      </Panel>
    {/if}
  {/if}

  {#if tab === 'audit'}
    <Panel>
      <div class="panel-header">
        <h2>Audit Log</h2>
        <Button variant="outline" on:click={refreshAudit} disabled={auditLoading}>Refresh</Button>
      </div>
      {#if auditError}
        <Alert tone="error">{auditError}</Alert>
      {/if}
      {#if auditLoading}
        <p>Loading audit events...</p>
      {:else if auditEvents.length === 0}
        <p>No audit events available.</p>
      {:else}
        <table>
          <thead>
            <tr>
              <th>Time</th>
              <th>Actor</th>
              <th>Action</th>
              <th>Subject</th>
            </tr>
          </thead>
          <tbody>
            {#each auditEvents as event}
              <tr>
                <td>{event.created_at}</td>
                <td>{event.actor_type}:{event.actor_id}</td>
                <td>{event.action}</td>
                <td>{event.subject}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      {/if}
    </Panel>
  {/if}
</main>

<style>
  :global(body) {
    margin: 0;
    font-family: 'Alegreya Sans', 'Trebuchet MS', sans-serif;
    background: radial-gradient(circle at top right, #fbe6c2, #f4efe4 60%, #ece7dc);
    color: #2f2a22;
  }

  main {
    max-width: 1080px;
    margin: 0 auto;
    padding: 1.5rem 1rem 3rem;
  }

  header h1 {
    margin: 0;
  }

  header p {
    margin: 0.25rem 0 1rem;
    color: #6c5d4b;
  }

  h2 {
    margin: 0;
    font-size: 1rem;
    text-transform: uppercase;
    letter-spacing: 0.03em;
  }

  nav {
    display: flex;
    gap: 0.5rem;
    margin: 1rem 0;
  }

  .auth-row {
    display: grid;
    grid-template-columns: 1fr auto auto;
    gap: 0.5rem;
    margin-bottom: 0.5rem;
    align-items: center;
  }

  .grid {
    display: grid;
    gap: 1rem;
    grid-template-columns: repeat(auto-fit, minmax(280px, 1fr));
  }

  .panel-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: 0.75rem;
  }

  label {
    display: block;
    margin: 0.6rem 0 0.3rem;
    font-size: 0.84rem;
    color: #5a4632;
  }

  .label {
    margin: 0.6rem 0 0.3rem;
    font-size: 0.84rem;
    color: #5a4632;
  }

  .targets {
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem;
    margin: 0.4rem 0 0.8rem;
  }

  .targets button {
    border: 1px solid #cdb89a;
    border-radius: 999px;
    background: #fff;
    padding: 0.25rem 0.65rem;
    cursor: pointer;
  }

  .targets button.selected {
    background: #2f2a22;
    color: #fff;
    border-color: #2f2a22;
  }

  table {
    width: 100%;
    border-collapse: collapse;
    font-size: 0.9rem;
  }

  th,
  td {
    text-align: left;
    padding: 0.45rem;
    border-bottom: 1px solid #e3daca;
  }

  th {
    color: #5a4632;
    font-size: 0.78rem;
    text-transform: uppercase;
    letter-spacing: 0.03em;
  }

  .list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.45rem;
  }

  .list button {
    width: 100%;
    display: flex;
    justify-content: space-between;
    align-items: center;
    border: 1px solid #dccdb3;
    border-radius: 10px;
    background: #fff;
    padding: 0.5rem 0.65rem;
    cursor: pointer;
  }

  .output {
    min-height: 160px;
    max-height: 340px;
    overflow: auto;
    background: #1f1b16;
    color: #d9f2cb;
    border-radius: 10px;
    padding: 0.7rem;
    font-family: ui-monospace, Menlo, Monaco, 'Cascadia Mono', 'Segoe UI Mono', monospace;
    font-size: 0.82rem;
    white-space: pre-wrap;
  }

  @media (max-width: 700px) {
    .auth-row {
      grid-template-columns: 1fr;
    }
  }
</style>
