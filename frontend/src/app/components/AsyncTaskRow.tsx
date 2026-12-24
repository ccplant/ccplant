import { useState } from 'react';
import { StatusPill } from '@/design-system';
import type { SessionMessage } from '@/types/agentapi';

export default function AsyncTaskRow({ task, onStopAsyncTask }: {
  task: NonNullable<SessionMessage['asyncTask']>;
  onStopAsyncTask: (taskId: string) => Promise<void>;
}) {
  const [taskStopState, setTaskStopState] = useState<'idle' | 'stopping' | 'failed'>('idle');
  const { id, name, description, summary, state, canStop } = task;
  const active = state === 'queued' || state === 'running' || state === 'paused';
  const labels: Record<string, string> = {
    queued: '待機中', running: '実行中', paused: '一時停止', completed: '完了',
    failed: '失敗', stopped: '停止', cancelled: 'キャンセル',
  };
  const tone = state === 'failed' ? 'danger' : state === 'completed' ? 'success' : 'neutral';
  return (
    <div className="break-words px-3 py-2 text-sm">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-semibold">{name || description || id}</span>
        {state && <StatusPill tone={tone}>{labels[state] ?? state}</StatusPill>}
        {active && canStop && (
          <button
            type="button"
            className="text-sm underline disabled:opacity-60"
            disabled={taskStopState === 'stopping'}
            onClick={() => {
              setTaskStopState('stopping');
              void onStopAsyncTask(id).catch(() => setTaskStopState('failed'));
            }}
          >
            {taskStopState === 'stopping' ? '停止を要求しました' : 'タスクを停止'}
          </button>
        )}
      </div>
      {description && name && <p className="whitespace-pre-wrap">{description}</p>}
      {summary && <p className="whitespace-pre-wrap">{summary}</p>}
      {active && taskStopState === 'failed' && <p role="alert">タスクを停止できませんでした</p>}
    </div>
  );
}
