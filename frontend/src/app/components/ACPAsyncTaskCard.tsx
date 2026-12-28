'use client';

import { useState } from 'react';
import { Square } from 'lucide-react';
import { actionClass, Alert, ResourceRow, StatusPill } from '@/design-system';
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

export default function ACPAsyncTaskCard({ task, onStop, inline }: {
  task: NonNullable<SessionMessage['asyncTask']>;
  onStop?: () => Promise<void>;
  inline?: boolean;
}) {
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

  const stopButton = active && (task.canStop || pending) && onStop && (
    <button
      type="button"
      className={inline
        ? 'inline-flex h-7 w-7 shrink-0 items-center justify-center rounded text-red-600 hover:bg-red-100 disabled:opacity-50 dark:text-red-400 dark:hover:bg-red-950'
        : actionClass('quiet')}
      disabled={pending}
      aria-label={`Stop ${inline ? 'tool' : name}`}
      title={inline ? (pending ? 'Stopping…' : 'Stop tool') : undefined}
      onClick={() => void stop()}
    >
      {inline ? <Square size={12} aria-hidden="true" /> : pending ? 'Stopping…' : 'Stop task'}
    </button>
  );

  if (inline) {
    return (
      <>
        {stopButton}
        {active && error && <span role="alert" className="text-xs text-red-600 dark:text-red-400">{error}</span>}
      </>
    );
  }

  return (
    <ResourceRow actions={stopButton}>
      <strong>{name}</strong>{' '}
      <StatusPill tone={task.state === 'failed' ? 'danger' : task.state === 'completed' ? 'success' : 'neutral'}>
        {task.state ? labels.get(task.state) ?? task.state : 'Background task'}
        {task.replayed && ' (history)'}
      </StatusPill>
      {task.description && <p>{task.description}</p>}
      {task.summary && <p>{task.summary}</p>}
      {task.state === 'failed' && task.error && <p>{task.error}</p>}
      {active && error && <Alert tone="danger">{error}</Alert>}
    </ResourceRow>
  );
}
