import type { SessionMessage } from '../types/agentapi';

export interface ACPSessionEvent {
  sessionUpdate: string;
  subagent?: SessionMessage['subagent'];
  content?: unknown;
  asyncTaskId?: unknown;
  toolCallId?: unknown;
  workType?: unknown;
  stopReason?: unknown;
  canStop?: unknown;
  stopping?: unknown;
  state?: unknown;
  name?: unknown;
  compactionId?: unknown;
  status?: string;
  summary?: unknown;
  error?: unknown;
  severity?: unknown;
  title?: string;
  description?: unknown;
  message?: unknown;
  action?: unknown;
  fileChanges?: unknown;
  _meta?: { jetbrains?: { air?: { version?: unknown; sessionFailure?: unknown } } };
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

export function hasSessionFailureError(data: unknown): boolean {
  if (!data || typeof data !== 'object') return false;
  const payload = data as Pick<ACPSessionEvent, '_meta'>;
  return sessionEventMessage({ sessionUpdate: 'session_info_update', _meta: payload._meta }, 0, '')
    ?.sessionFailure?.severity === 'error';
}

export function sessionEventMessage(update: ACPSessionEvent, id: number, time: string, replayed = false): SessionMessage | undefined {
  const base = { id, time, role: 'agent' as const, content: '' };
  if (update.sessionUpdate === '_ccplant_subagent_event' && update.subagent?.sessionId && update.subagent.update) {
    return { ...base, subagent: update.subagent };
  }
  if (update.sessionUpdate === 'session_info_update') {
    const report = update.fileChanges;
    if (report && typeof report === 'object') {
      const { requestId, paths, declaredComplete, truncated, status } = report as Record<string, unknown>;
      if (typeof requestId === 'string' && Array.isArray(paths) &&
          (status === 'reported' || status === 'unavailable')) {
        return { ...base, fileChanges: {
          id: requestId,
          paths: paths.filter((path): path is string => typeof path === 'string'),
          partial: declaredComplete !== true || truncated === true,
          unavailable: status === 'unavailable',
        } };
      }
    }
    const air = update._meta?.jetbrains?.air;
    if (air?.version !== 1 || !air.sessionFailure || typeof air.sessionFailure !== 'object') return;
    const record = air.sessionFailure as Record<string, unknown>;
    if (typeof record.id !== 'string' || !record.id || typeof record.revision !== 'number' ||
        !Number.isSafeInteger(record.revision) || record.revision < 1 ||
        typeof record.title !== 'string' || !record.title ||
        (record.severity !== 'warning' && record.severity !== 'error')) return;
    return {
      ...base,
      content: typeof record.details === 'string' ? record.details : '',
      sessionFailure: {
        id: record.id, revision: record.revision, title: record.title, severity: record.severity,
        code: typeof record.reason === 'string' ? record.reason :
          typeof record.category === 'string' ? record.category : 'unknown',
        retryable: Array.isArray(record.actions) && record.actions.includes('retry'),
      },
    };
  }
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

  if (update.sessionUpdate === 'background_foreground_state' && typeof update.state === 'string') {
    return { ...base, acpForeground: {
      state: replayed ? 'suspended' : update.state,
      stopReason: !replayed && typeof update.stopReason === 'string' ? update.stopReason : undefined,
    } };
  }

  if (typeof update.asyncTaskId === 'string' && update.asyncTaskId) {
    return {
      ...base,
      asyncTask: {
        id: update.asyncTaskId,
        toolCallId: typeof update.toolCallId === 'string' ? update.toolCallId : undefined,
        workType: update.sessionUpdate === 'background_work_update' && typeof update.workType === 'string'
          ? update.workType : undefined,
        canStop: typeof update.canStop === 'boolean' ? update.canStop : undefined,
        stopping: update.sessionUpdate === 'background_work_update' ? update.stopping === true : undefined,
        state: update.state === 'stopped' ? 'cancelled' :
          typeof update.state === 'string' ? update.state :
          update.sessionUpdate === 'async_task_spawned' ? 'running' : undefined,
        replayed,
        name: typeof update.name === 'string' ? update.name : undefined,
        description: typeof update.description === 'string' ? update.description : undefined,
        summary: typeof update.summary === 'string' ? update.summary : undefined,
        error: typeof update.error === 'string' ? update.error :
          update.error && typeof update.error === 'object' && 'message' in update.error &&
          typeof update.error.message === 'string' ? update.error.message : undefined,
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

/** Project the optional ccplant background view attached to a native v2 event. */
export function backgroundWorkMessages(events: ACPSessionEvent[] | undefined, nextId: () => number): SessionMessage[] {
  if (!Array.isArray(events)) return [];
  const time = new Date().toISOString();
  return events.flatMap(event => {
    if (event?.sessionUpdate !== 'background_work_update' && event?.sessionUpdate !== 'background_foreground_state') return [];
    const message = sessionEventMessage(event, nextId(), time);
    return message ? [message] : [];
  });
}

export function isTerminalAsyncTask(state?: string): boolean {
  return state === 'completed' || state === 'failed' || state === 'cancelled' || state === 'exited';
}

/** Fold task and compaction updates at their first timeline position. */
export function sessionEventMessages(messages: SessionMessage[]): SessionMessage[] {
  const tasks = new Map<string, number>();
  const compactions = new Map<string, number>();
  const failures = new Map<string, number>();
  const diffs = new Map<string, NonNullable<SessionMessage['diffs']>>();
  for (const message of messages) {
    const update = message.toolDiffUpdate;
    if (update) diffs.set(update.toolCallId, update.diffs);
  }
  const result: SessionMessage[] = [];
  for (const message of messages) {
    if (message.toolDiffUpdate) continue;
    if (message.acpForeground) {
      if (message.acpForeground.state === 'suspended') {
        for (const position of tasks.values()) {
          const previous = result[position];
          const task = previous.asyncTask!;
          if (task.workType && !isTerminalAsyncTask(task.state)) {
            result[position] = { ...previous, asyncTask: { ...task, state: 'unconfirmed', canStop: false, stopping: false } };
          }
        }
      }
      continue;
    }
    const failure = message.sessionFailure;
    if (failure) {
      const position = failures.get(failure.id) ?? result.length;
      const previous = result[position];
      if (!previous || failure.revision > previous.sessionFailure!.revision) {
        failures.set(failure.id, position);
        result[position] = { ...message, id: previous?.id ?? message.id, time: previous?.time ?? message.time };
      }
      continue;
    }
    const toolDiffs = message.toolUseId && diffs.get(message.toolUseId);
    if (toolDiffs) {
      result.push({ ...message, diffs: toolDiffs });
      continue;
    }
    const task = message.asyncTask;
    if (task) {
      const key = JSON.stringify([task.workType, task.id]);
      const position = tasks.get(key) ?? result.length;
      const previous = result[position];
      const current = previous?.asyncTask;
      const sameLifecycle = !current || current.replayed === task.replayed;
      const historicalPatch = !!current && !current.replayed && task.replayed;
      const terminal = task.workType !== 'subagent' && isTerminalAsyncTask(current?.state);
      const queuedRegression = !task.workType && sameLifecycle && task.state === 'queued' &&
        (current?.state === 'running' || current?.state === 'paused');
      tasks.set(key, position);
      result[position] = {
        ...(previous ?? message),
        asyncTask: {
          id: task.id,
          toolCallId: current?.toolCallId ?? task.toolCallId,
          workType: task.workType,
          stopping: historicalPatch ? current?.stopping : task.stopping,
          canStop: historicalPatch ? current?.canStop : task.canStop ?? (sameLifecycle ? current?.canStop : undefined),
          state: historicalPatch || terminal || queuedRegression
            ? current?.state
            : task.state ?? (sameLifecycle ? current?.state : undefined) ?? 'running',
          replayed: historicalPatch || terminal ? current?.replayed : task.replayed,
          name: historicalPatch ? current?.name ?? task.name : task.name ?? current?.name,
          description: historicalPatch ? current?.description ?? task.description : task.description ?? current?.description,
          summary: historicalPatch ? current?.summary ?? task.summary : task.summary ?? current?.summary,
          error: historicalPatch || (terminal && task.state !== current?.state) ? current?.error :
            task.error ?? (sameLifecycle ? current?.error : undefined),
        },
      };
      continue;
    }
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
