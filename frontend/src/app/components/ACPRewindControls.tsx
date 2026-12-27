'use client';

import { useState } from 'react';
import { actionClass, Alert } from '@/design-system';
import type { ACPUserPromptInfo, createAgentAPIProxyClientFromStorage } from '@/lib/agentapi-proxy-client';

const refusalMessages: Record<string, string> = {
  busy: 'エージェントの処理が完了してから再試行してください。',
  backgroundWork: 'バックグラウンドタスクやサブエージェントが完了してから再試行してください。',
  beforeCompaction: 'この地点は直近の会話圧縮より前にあります。',
  pointUnavailable: 'この地点は利用できなくなりました。巻き戻し地点を再読み込みしてください。',
  workspaceConflict: 'ワークスペースに競合する変更があるため、巻き戻しを中止しました。',
  workspaceUnverifiable: 'ワークスペースのチェックポイントを検証できないため、巻き戻しを中止しました。',
  persistFailed: 'エージェントが巻き戻し結果を保存できませんでした。',
};

interface Props {
  client: NonNullable<ReturnType<typeof createAgentAPIProxyClientFromStorage>>;
  sessionId: string;
  acpSessionId?: string;
  disabled: boolean;
  revision: number;
  onRewind: (cursorId: string) => void;
}

export default function ACPRewindControls({ client, sessionId, acpSessionId, disabled, revision, onRewind }: Props) {
  const [loaded, setLoaded] = useState<{ revision: number; points: ACPUserPromptInfo[] } | null>(null);
  const [cursor, setCursor] = useState('');
  const [pending, setPending] = useState(false);
  const [feedback, setFeedback] = useState<string | null>(null);
  const points = loaded?.revision === revision ? loaded.points : undefined;

  async function loadPoints() {
    if (!acpSessionId) return;
    setPending(true);
    setFeedback(null);
    try {
      const history = await client.getACPMessageHistory(sessionId, acpSessionId);
      setLoaded({ revision, points: history.userPrompts.filter(prompt => prompt.rewindCursorId) });
      setCursor('');
    } catch {
      setFeedback('巻き戻し地点を読み込めませんでした。');
    } finally {
      setPending(false);
    }
  }

  async function rewind() {
    const point = points?.find(point => point.rewindCursorId === cursor);
    if (!acpSessionId || !point) return;
    const label = point.preview || `メッセージ ${point.index + 1}`;
    if (!window.confirm(`「${label}」以降の会話を削除し、ワークスペースをその直前のチェックポイントに戻します。競合する変更がある場合やチェックポイントを検証できない場合は中止します。この操作は元に戻せません。巻き戻しますか？`)) return;
    setPending(true);
    setFeedback(null);
    try {
      const result = await client.rewindACPSession(sessionId, acpSessionId, cursor);
      if (result.rewound) {
        setLoaded(null);
        setCursor('');
        onRewind(cursor);
      } else {
        setFeedback(refusalMessages[result.reason ?? ''] ?? 'エージェントが会話を巻き戻せませんでした。');
      }
    } catch {
      setFeedback('巻き戻し結果を確認できませんでした。');
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="grid gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <button className={actionClass()} type="button" onClick={loadPoints} disabled={pending || !acpSessionId}>
          巻き戻し地点を読み込む
        </button>
        {points?.length === 0 && <span>利用できる巻き戻し地点がありません。</span>}
        {!!points?.length && (
          <>
            <select aria-label="巻き戻し地点" value={cursor} onChange={event => setCursor(event.target.value)} disabled={pending}>
              <option value="">地点を選択</option>
              {points.map(point => (
                <option key={point.rewindCursorId} value={point.rewindCursorId}>
                  {`${point.index + 1}. ${point.preview || 'メッセージ'}`}
                </option>
              ))}
            </select>
            <button className={actionClass('danger')} type="button" onClick={rewind} disabled={pending || disabled || !cursor}>
              会話を巻き戻す
            </button>
          </>
        )}
      </div>
      {feedback && <Alert tone="warning" role="status">{feedback}</Alert>}
    </div>
  );
}
