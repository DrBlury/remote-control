-- Indexes supporting the web console's agent detail and history views.
CREATE INDEX IF NOT EXISTS idx_agent_sessions_agent_connected ON agent_sessions(agent_id, connected_at DESC);
CREATE INDEX IF NOT EXISTS idx_commands_created ON commands(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_command_targets_command ON command_targets(command_id, created_at);
