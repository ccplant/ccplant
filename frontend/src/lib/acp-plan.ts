import type { SessionMessage } from '../types/agentapi';

type PlanEntry = { content: string; status: string; priority: string };

export interface ACPPlanOperation {
  sessionUpdate: string;
  planId?: string;
  plan?: { planId: string } & (
    | { type: 'items'; entries: PlanEntry[] }
    | { type: 'markdown'; content: string; path?: string | null }
  );
}

export function acpPlanToMarkdown(entries: PlanEntry[]): string {
  const items = entries.map(entry => {
    const marker =
      entry.status === 'completed' ? '- [x]' :
      entry.status === 'in_progress' ? '- [~]' :
      entry.status === 'cancelled' ? '- [!]' : '- [ ]';
    const priority = entry.priority === 'high' ? ' 🔴' : entry.priority === 'low' ? ' 🔵' : '';
    return `${marker} ${entry.content}${priority}`;
  });
  return `## Plan\n\n${items.join('\n')}\n`;
}

export function planOperationMessage(update: ACPPlanOperation, id: number, time: string): SessionMessage | undefined {
  const plan = update.plan;
  const planId = update.sessionUpdate === 'plan_removed' ? update.planId : plan?.planId;
  if (!planId) return;
  let content = '';
  if (update.sessionUpdate === 'plan_update') {
    if (plan?.type === 'items' && Array.isArray(plan.entries)) {
      if (plan.entries.length) content = acpPlanToMarkdown(plan.entries);
    } else if (plan?.type === 'markdown' && typeof plan.content === 'string') {
      content = plan.content;
    } else {
      return;
    }
  }
  return { id, time, content, role: 'agent', type: 'plan', planOperation: { id: planId, hidden: !content } };
}

// Resolve replacements across loaded history pages and live events. Retain
// removals in the source messages so loading an older page cannot revive a plan.
export function visiblePlanMessages(messages: SessionMessage[]): SessionMessage[] {
  const latest = new Map<string, SessionMessage>();
  for (const message of messages) {
    if (message.planOperation) latest.set(message.planOperation.id, message);
  }
  return messages.filter(message => {
    const operation = message.planOperation;
    return !operation || (!operation.hidden && latest.get(operation.id) === message);
  });
}
