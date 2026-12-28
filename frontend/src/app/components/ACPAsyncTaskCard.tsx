'use client';

import { useState } from 'react';
import { actionClass, Alert, ResourceRow } from '@/design-system';
import { isTerminalAsyncTask } from '../../lib/acp-session-events';
import type { SessionMessage } from '../../types/agentapi';
import ActivityHeader from './ActivityHeader';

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

export default function ACPAsyncTaskCard({ task, timestamp, onStop }: {
  task: NonNullable<SessionMessage['asyncTask']>;
  timestamp: string;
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
    <div className="min-w-0 px-4 py-0.5 sm:px-6">
      <ActivityHeader
        title="Background task"
        briefInfo={name}
        wrapBrief={expanded}
        timestamp={timestamp}
        isExpanded={expanded}
        onToggle={() => setExpanded(previous => !previous)}
        hasResult={task.state === 'completed' || task.state === 'failed'}
        isSuccess={task.state === 'completed'}
        statusIndicator={
          <span className="ml-2 shrink-0 text-xs text-gray-500 dark:text-gray-400">
            {task.state ? labels.get(task.state) ?? task.state : null}
            {task.replayed && ' (history)'}
          </span>
        }
      />
      {expanded && (task.description || task.summary || failure || canStop || (active && error)) && (
        <ResourceRow className="ml-3 mt-1 mb-2 [overflow-wrap:anywhere]" actions={canStop && (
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
