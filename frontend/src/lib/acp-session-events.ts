import type { SessionMessage } from '../types/agentapi';

export interface ACPSessionEvent {
  sessionUpdate: string;
  content?: unknown;
  compactionId?: unknown;
  status?: string;
  summary?: unknown;
  error?: unknown;
  severity?: unknown;
  title?: string;
  description?: unknown;
  message?: unknown;
  action?: unknown;
}

function summaryText(block: unknown): string[] {
  if (typeof block === 'object' && block !== null && 'type' in block &&
      block.type === 'text' && 'text' in block && typeof block.text === 'string') {
    return [block.text];
  }
  return [];
}

function noticeAction(action: unknown): { label: string; url: string } | undefined {
  if (typeof action !== 'object' || action === null ||
      !('label' in action) || typeof action.label !== 'string' ||
      !('url' in action) || typeof action.url !== 'string') return;
  try {
    const url = new URL(action.url);
    if (url.protocol === 'https:' || url.protocol === 'http:') {
      return { label: action.label, url: url.href };
    }
  } catch {
    // Ignore malformed action URLs.
  }
}

export function sessionEventMessage(update: ACPSessionEvent, id: number, time: string): SessionMessage | undefined {
  const base = { id, time, role: 'agent' as const, content: '' };
  if (update.sessionUpdate === 'notice') {
    if (typeof update.title !== 'string' || !update.title.trim()) return;
    return {
      ...base,
      content: typeof update.description === 'string' ? update.description :
        typeof update.message === 'string' ? update.message : '',
      notice: {
        title: update.title,
        severity: typeof update.severity === 'string' ? update.severity : 'info',
        action: noticeAction(update.action),
      },
    };
  }

  if (typeof update.compactionId !== 'string' || !update.compactionId) return;
  if (update.sessionUpdate === 'compaction_summary_chunk') {
    return { ...base, compaction: { id: update.compactionId, chunk: summaryText(update.content) } };
  }
  return {
    ...base,
    compaction: {
      id: update.compactionId,
      status: update.status,
      summary: update.summary === null ? [] :
        Array.isArray(update.summary) ? update.summary.flatMap(summaryText) : undefined,
      error: update.error === null || typeof update.error === 'string' ? update.error : undefined,
    },
  };
}

/** Reconstruct the compaction at its first timeline position across history pages and live events. */
export function sessionEventMessages(messages: SessionMessage[]): SessionMessage[] {
  const compactions = new Map<string, number>();
  const result: SessionMessage[] = [];
  for (const message of messages) {
    const update = message.compaction;
    if (!update) {
      result.push(message);
      continue;
    }
    const position = compactions.get(update.id) ?? result.length;
    const previous = result[position];
    const summary = update.summary ?? previous?.compaction?.summary ?? [];
    compactions.set(update.id, position);
    result[position] = {
      ...(previous ?? message),
      compaction: {
        id: update.id,
        status: update.status ?? previous?.compaction?.status ?? 'in_progress',
        summary: update.chunk ? [...summary, ...update.chunk] : summary,
        error: update.error === undefined ? previous?.compaction?.error : update.error,
      },
    };
  }
  return result;
}
