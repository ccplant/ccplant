'use client';

import { useState } from 'react';
import { actionClass, Alert, ResourceRow } from '@/design-system';
import { isTerminalAsyncTask } from '../../lib/acp-session-events';
import type { SessionMessage } from '../../types/agentapi';

const labels = new Map([
  ['queued', 'Queued'],
  ['running', 'Running'],
  ['paused', 'Paused'],
  ['unconfirmed', 'Unconfirmed'],
  ['requires_action', 'Waiting for action'],
  ['completed', 'Completed'],
  ['exited', 'Exited'],
  ['failed', 'Failed'],
  ['cancelled', 'Cancelled'],
]);

export default function ACPAsyncTaskCard({ task, onStop }: {
  task: NonNullable<SessionMessage['asyncTask']>;
  onStop?: () => Promise<void>;
}) {
  const [expanded, setExpanded] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [error, setError] = useState('');
  const active = !task.replayed && !!task.state && task.state !== 'unconfirmed' && !isTerminalAsyncTask(task.state);
  const name = task.name || task.id;
  const pending = stopping || task.stopping;

  async function stop() {
    setStopping(true);
    setError('');
    try {
      await onStop?.();
      if (task.workType) setStopping(false);
    } catch {
      setStopping(false);
      setError('Could not stop the background task. Try again.');
    }
  }

  const canStop = active && (task.canStop || pending) && onStop;
  const failure = task.state === 'failed' && task.error;

  return (
    <div className="min-w-0 px-3">
      <button type="button" aria-expanded={expanded} onClick={() => setExpanded(previous => !previous)}
        className="flex w-full items-start gap-2 py-1.5 text-left text-xs text-gray-500 hover:text-gray-800 dark:text-gray-400 dark:hover:text-gray-200">
        <span className="shrink-0">Background task</span>
        <span className="min-w-0 flex-1">
          <span className={expanded ? 'block [overflow-wrap:anywhere]' : 'block max-w-[48ch] truncate'}>{name}</span>
        </span>
        <span className="shrink-0">
          {task.state ? labels.get(task.state) ?? task.state : null}
          {task.replayed && ' (history)'}
        </span>
        <span className="shrink-0" aria-hidden="true">{expanded ? '−' : '+'}</span>
      </button>
      {expanded && (task.description || task.summary || failure || canStop || (active && error)) && (
        <ResourceRow className="[overflow-wrap:anywhere]" actions={canStop && (
          <button type="button" className={actionClass('quiet')} disabled={pending}
            aria-label={`Stop ${name}`} onClick={() => void stop()}>
            {pending ? 'Stopping…' : 'Stop task'}
          </button>
        )}>
          {task.description && <p>{task.description}</p>}
          {task.summary && <p>{task.summary}</p>}
          {failure && <p>{failure}</p>}
          {active && error && <Alert tone="danger">{error}</Alert>}
        </ResourceRow>
      )}
    </div>
  );
}
