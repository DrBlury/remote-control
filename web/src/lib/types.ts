// Mirrors the JSON views served by control-plane/internal/webapi.

export type AgentStatus = 'online' | 'stale' | 'offline';
export type CommandStatus = 'pending' | 'running' | 'succeeded' | 'failed' | 'timed_out' | 'cancelled';
export type TargetStatus = 'pending' | 'assigned' | 'running' | 'succeeded' | 'failed' | 'timed_out' | 'cancelled';

export interface Agent {
  id: string;
  hostname: string;
  os: string;
  arch: string;
  version: string;
  status: AgentStatus;
  connected: boolean;
  labels: Record<string, string>;
  fingerprint: string;
  identity_bound: boolean;
  /** Interactive features of a connected agent: terminal, files, desktop. */
  capabilities: string[];
  last_seen_at: string | null;
  created_at: string;
}

export interface CommandSpec {
  shell: boolean;
  shell_command: string;
  executable: string;
  args: string[];
  timeout_seconds: number;
  working_dir: string;
  environment: Record<string, string>;
}

export interface CommandTarget {
  id: string;
  command_id: string;
  agent_id: string;
  status: TargetStatus;
  exit_code: number | null;
  error: string;
  started_at: string | null;
  finished_at: string | null;
}

export interface Command {
  id: string;
  idempotency_key: string;
  created_by: string;
  status: CommandStatus;
  summary: string;
  spec: CommandSpec;
  targets: CommandTarget[];
  target_counts: Partial<Record<TargetStatus, number>>;
  created_at: string;
  updated_at: string;
}

export interface AgentTarget extends CommandTarget {
  command_status: CommandStatus;
  summary: string;
  created_by: string;
  created_at: string;
}

export interface Session {
  id: string;
  remote_addr: string;
  connected_at: string;
  disconnected_at: string | null;
  disconnect_reason: string;
}

export interface AgentDetail {
  agent: Agent;
  sessions: Session[];
  recent_targets: AgentTarget[];
}

export interface OutputChunk {
  seq: number;
  stream: 'stdout' | 'stderr';
  data: string;
  created_at: string;
}

export interface AuditEvent {
  id: number;
  actor_type: string;
  actor_id: string;
  action: string;
  subject_type: string;
  subject_id: string;
  metadata: Record<string, unknown>;
  created_at: string;
}

export interface OperatorSession {
  operator_id: string;
  display_name: string;
  roles: string[];
  permissions: {
    run_commands: boolean;
    cancel_commands: boolean;
    view_audit: boolean;
    manage_agents: boolean;
    terminal: boolean;
    files: boolean;
    desktop: boolean;
  };
  server_time: string;
  version: string;
}

export interface Overview {
  agents: Record<AgentStatus | 'total', number>;
  commands: Record<CommandStatus | 'total', number>;
  targets: Record<'succeeded' | 'failed' | 'timed_out' | 'cancelled', number>;
  queue_depth: number;
  recent_commands: Command[];
  server_time: string;
}

export interface Page<T> {
  items: T[];
  total: number;
  page: number;
  page_size: number;
}

export interface CreateCommandInput {
  idempotency_key: string;
  agent_ids: string[];
  spec: CommandSpec;
}

export interface LiveEvent {
  type: 'agent' | 'command';
  agent_id?: string;
  command_id?: string;
  target_id?: string;
  status?: string;
  at: string;
}

export type FileKind = 'file' | 'dir' | 'symlink' | 'other';

export interface FileEntry {
  name: string;
  path: string;
  kind: FileKind;
  size: number;
  modified?: string;
  mode?: string;
  hidden: boolean;
  /** For symbolic links: the kind of the target, or "missing". */
  target_kind?: FileKind | 'missing';
  link_target?: string;
}

export interface FileListing {
  path: string;
  parent: string | null;
  separator: string;
  home: string;
  roots: string[];
  entries: FileEntry[];
  truncated: boolean;
}

export interface SessionTicket {
  session_id: string;
  ticket: string;
  expires_at: string;
}
