// Prefill for the "Run command" page (used by "Run again" and agent actions).
import type { CommandSpec } from './types';

export const draft = $state({
  agentIds: [] as string[],
  spec: null as CommandSpec | null,
});

export function setDraft(agentIds: string[], spec: CommandSpec | null = null): void {
  draft.agentIds = [...agentIds];
  draft.spec = spec ? structuredClone($state.snapshot(spec)) : null;
}

export function takeDraft(): { agentIds: string[]; spec: CommandSpec | null } {
  const value = { agentIds: [...draft.agentIds], spec: draft.spec ? $state.snapshot(draft.spec) : null };
  draft.agentIds = [];
  draft.spec = null;
  return value;
}
