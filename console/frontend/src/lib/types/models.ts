export type Agent = {
  id: string;
  hostname: string;
  os: string;
  arch: string;
  version: string;
  status: string;
  last_seen_rfc: string;
};

export type CommandTarget = {
  id: string;
  agent_id: string;
  status: string;
  exit_code: number;
  error: string;
  started_at: string;
  finished_at: string;
};

export type Command = {
  id: string;
  idempotency_key: string;
  created_by: string;
  status: string;
  created_at: string;
  updated_at: string;
  targets: CommandTarget[];
};

export type CreateCommandInput = {
  idempotency_key: string;
  executable: string;
  args: string[];
  shell: boolean;
  shell_command: string;
  timeout_seconds: number;
  working_dir: string;
  environment: Record<string, string>;
  agent_ids: string[];
};

export type AuditEvent = {
  id: number;
  actor_id: string;
  actor_type: string;
  action: string;
  subject: string;
  created_at: string;
};

export type OutputChunk = {
  seq: number;
  stream: string;
  payload: string;
};
