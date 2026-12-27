'use client';

import { useMemo, useState } from 'react';
import { Alert, ResourceList, ResourceRow, StatusPill, actionClass } from '@/design-system';
import type { SessionMessage } from '@/types/agentapi';

type Update = NonNullable<SessionMessage['subagent']>['update'];
type Child = {
  id: string;
  parent: string;
  metadata: Update;
  updates: Update[];
  children: Child[];
};

function tree(messages: SessionMessage[], root: string) {
  const children = new Map<string, Child>();
  const roots: Child[] = [];
  const exchanges: Update[] = [];
  for (const { subagent } of messages) {
    if (!subagent) continue;
    const { sessionId, update } = subagent;
    const parent = children.get(sessionId);
    const id = update.sessionId;
    if (update.sessionUpdate === 'subagent_update' && typeof id === 'string' && id && id !== root && id !== sessionId) {
      const existing = children.get(id);
      if (existing?.parent === sessionId) {
        existing.metadata = { ...existing.metadata, ...update };
        if (update.state?.state === 'idle' && update.state.stopReason === 'cancelled') {
          existing.updates.push(update);
        }
      } else if (!existing && (parent || sessionId === root)) {
        const child = { id, parent: sessionId, metadata: update, updates: [], children: [] };
        children.set(id, child);
        (parent?.children ?? roots).push(child);
      }
    } else if (parent) {
      parent.updates.push(update);
    } else if (sessionId === root && ['session_message', 'session_message_chunk'].includes(update.sessionUpdate)) {
      exchanges.push(update);
    }
  }
  return { children: roots, exchanges };
}

function textContent(content: unknown): string {
  if (Array.isArray(content)) return content.map(textContent).join('');
  if (content && typeof content === 'object' && 'text' in content && typeof content.text === 'string') {
    return content.text;
  }
  if (content && typeof content === 'object' && 'type' in content && content.type === 'session' &&
      'sessionId' in content && typeof content.sessionId === 'string') return content.sessionId;
  if (content && typeof content === 'object' && 'content' in content) return textContent(content.content);
  return '';
}

function transcript(updates: Update[]) {
  const entries = new Map<string, string>();
  const tools = new Map<string, { title: string; status: string; text: string }>();
  const toolText = (tool: { title: string; status: string; text: string }) =>
    [tool.title, tool.status, tool.text].filter(Boolean).join(' · ');
  let previousKind = '';
  let previousKey = '';
  updates.forEach((update, index) => {
    const kind = update.sessionUpdate;
    const text = textContent(update.content);
    const key = update.toolCallId ? `tool:${update.toolCallId}` : update.messageId ? `message:${update.messageId}` : (
      kind === previousKind && kind.endsWith('_chunk') ? previousKey : `event:${index}`
    );
    previousKind = kind;
    previousKey = key;
    if (kind === 'subagent_update') {
      for (const [toolKey, tool] of tools) {
        if (['', 'pending', 'running', 'in_progress'].includes(tool.status)) {
          tool.status = 'cancelled';
          entries.set(toolKey, toolText(tool));
        }
      }
    } else if (update.toolCallId) {
      const previous = tools.get(key);
      const tool = {
        title: (typeof update.title === 'string' && update.title) || previous?.title || update.toolCallId,
        status: update.status ?? previous?.status ?? '',
        text: update.content === undefined ? previous?.text ?? '' : text,
      };
      tools.set(key, tool);
      entries.set(key, toolText(tool));
    } else if (kind.endsWith('_chunk') && text) {
      entries.set(key, (entries.get(key) ?? '') + text);
    } else if (update.content !== undefined) {
      entries.set(key, text);
    }
  });
  return Array.from(entries).filter(([, text]) => text);
}

function SubagentRow({ child, connected, onCancel }: { child: Child; connected: boolean; onCancel: (id: string) => Promise<void> }) {
  const [pending, setPending] = useState(false);
  const [error, setError] = useState(false);
  const { state, title, description, capabilities } = child.metadata;
  const active = state?.state === 'running' || state?.state === 'requires_action';
  const canCancel = connected && capabilities?.cancel && active;
  const status = !connected && active ? 'unknown' : state?.state ?? 'unknown';

  async function cancel() {
    setPending(true);
    setError(false);
    try {
      await onCancel(child.id);
    } catch {
      setError(true);
    } finally {
      setPending(false);
    }
  }

  return (
    <li>
      <ResourceRow actions={canCancel && (
        <button type="button" className={actionClass('secondary')} disabled={pending} onClick={cancel}>停止</button>
      )}>
        <details>
          <summary>
            {(typeof title === 'string' && title) || child.id}{' '}
            <StatusPill>{[status, state?.stopReason].filter(Boolean).join(' · ')}</StatusPill>
          </summary>
          {typeof description === 'string' && description && <p>{description}</p>}
          {transcript(child.updates).map(([key, text]) => <p className="whitespace-pre-wrap break-words" key={key}>{text}</p>)}
        </details>
        {error && <Alert tone="danger">子セッションを停止できませんでした</Alert>}
      </ResourceRow>
      {child.children.length > 0 && (
        <ul className="ml-4">
          {child.children.map(nested => <SubagentRow key={nested.id} child={nested} connected={connected} onCancel={onCancel} />)}
        </ul>
      )}
    </li>
  );
}

export function ACPSubagentTree({ messages, root, connected, onCancel }: {
  messages: SessionMessage[];
  root: string;
  connected: boolean;
  onCancel: (id: string) => Promise<void>;
}) {
  const { children, exchanges } = useMemo(() => tree(messages, root), [messages, root]);
  if (children.length === 0 && exchanges.length === 0) return null;
  return (
    <section aria-label="サブエージェント">
      {exchanges.length > 0 && (
        <details>
          <summary>セッション間メッセージ</summary>
          {transcript(exchanges).map(([key, text]) => <p className="whitespace-pre-wrap break-words" key={key}>{text}</p>)}
        </details>
      )}
      <ResourceList>
        <ul>{children.map(child => <SubagentRow key={child.id} child={child} connected={connected} onCancel={onCancel} />)}</ul>
      </ResourceList>
    </section>
  );
}
