import type { Agent, AuditEvent, Command, CreateCommandInput, OutputChunk } from '../types/models';

type WailsApp = {
  SetToken(token: string): Promise<void>;
  Health(): Promise<string>;
  ListAgents(pageSize: number, page: number): Promise<Agent[]>;
  ListCommands(pageSize: number, page: number): Promise<Command[]>;
  GetCommand(commandID: string): Promise<Command>;
  CreateCommand(input: CreateCommandInput): Promise<Command>;
  ReadCommandOutput(commandTargetID: string, fromSeq: number, maxChunks: number): Promise<OutputChunk[]>;
  ListAuditEvents(pageSize: number, page: number): Promise<AuditEvent[]>;
};

declare global {
  interface Window {
    go?: {
      main?: {
        App?: WailsApp;
      };
    };
  }
}

const mockAgents: Agent[] = [
  {
    id: 'mock-agent-1',
    hostname: 'dev-host',
    os: 'darwin',
    arch: 'arm64',
    version: 'mock',
    status: 'ONLINE',
    last_seen_rfc: new Date().toISOString(),
  },
];

const mockCommands: Command[] = [];

function app(): WailsApp | null {
  return window.go?.main?.App ?? null;
}

export async function setToken(token: string): Promise<void> {
  const bridge = app();
  if (!bridge) return;
  await bridge.SetToken(token);
}

export async function health(): Promise<string> {
  const bridge = app();
  if (!bridge) return 'mock';
  return bridge.Health();
}

export async function listAgents(): Promise<Agent[]> {
  const bridge = app();
  if (!bridge) return mockAgents;
  return bridge.ListAgents(100, 0);
}

export async function listCommands(): Promise<Command[]> {
  const bridge = app();
  if (!bridge) return mockCommands;
  return bridge.ListCommands(100, 0);
}

export async function getCommand(commandID: string): Promise<Command> {
  const bridge = app();
  if (!bridge) {
    const found = mockCommands.find((item) => item.id === commandID);
    if (!found) {
      throw new Error('command not found');
    }
    return found;
  }
  return bridge.GetCommand(commandID);
}

export async function createCommand(input: CreateCommandInput): Promise<Command> {
  const bridge = app();
  if (!bridge) {
    const created: Command = {
      id: `mock-${Date.now()}`,
      idempotency_key: input.idempotency_key,
      created_by: 'mock',
      status: 'PENDING',
      created_at: new Date().toISOString(),
      updated_at: new Date().toISOString(),
      targets: input.agent_ids.map((agentID, index) => ({
        id: `mock-target-${index}`,
        agent_id: agentID,
        status: 'PENDING',
        exit_code: 0,
        error: '',
        started_at: '',
        finished_at: '',
      })),
    };
    mockCommands.unshift(created);
    return created;
  }
  return bridge.CreateCommand(input);
}

export async function readCommandOutput(commandTargetID: string, fromSeq: number): Promise<OutputChunk[]> {
  const bridge = app();
  if (!bridge) {
    return [];
  }
  return bridge.ReadCommandOutput(commandTargetID, fromSeq, 250);
}

export async function listAuditEvents(): Promise<AuditEvent[]> {
  const bridge = app();
  if (!bridge) return [];
  return bridge.ListAuditEvents(100, 0);
}
