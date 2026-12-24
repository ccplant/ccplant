'use client';

import { useEffect, useState } from 'react';
import { AgentAPIProxyClient, AgentAPIProxyError } from '../../lib/agentapi-proxy-client';
import { SessionMessage } from '../../types/agentapi';
import { SessionShareMode } from '../../types/share';

interface SessionShareChatProps {
  agentAPI: AgentAPIProxyClient;
  sessionId: string;
  initialMode: SessionShareMode;
}

export default function SessionShareChat({ agentAPI, sessionId, initialMode }: SessionShareChatProps) {
  const [mode, setMode] = useState(initialMode);
  const [messages, setMessages] = useState<SessionMessage[]>([]);
  const [turns, setTurns] = useState<Record<number, SessionMessage[]>>({});
  const [loadingEarlier, setLoadingEarlier] = useState(false);
  const [earlierError, setEarlierError] = useState('');
  const [transport, setTransport] = useState<{ acpSessionId: string } | null>(null);
  const [draft, setDraft] = useState('');
  const [sending, setSending] = useState(false);
  const [historyError, setHistoryError] = useState('');
  const [sendError, setSendError] = useState('');

  useEffect(() => {
    let disposed = false;
    let timer: ReturnType<typeof setTimeout>;
    const refresh = async () => {
      try {
        const access = await agentAPI.getSessionAccess(sessionId);
        const acp = await agentAPI.getACPSessionInfo(sessionId);
        const acpHistory = acp ? await agentAPI.getACPMessageHistory(sessionId, acp.sessionId) : null;
        const history = acpHistory ?? await agentAPI.getSessionMessages(sessionId, { limit: 100, direction: 'tail' });
        if (!disposed) {
          setMode(access.mode === 'read_only' ? 'read_only' : 'read_write');
          if (acpHistory) {
            const turn = acpHistory.userPromptIndex ?? 0;
            setTurns(previous => ({ ...previous, [turn]: acpHistory.messages }));
          } else {
            setTurns({});
            setMessages(history.messages);
          }
          setTransport({ acpSessionId: acp?.sessionId || '' });
          setHistoryError('');
        }
      } catch (err) {
        if (!disposed) {
          setTransport(null);
          if (err instanceof AgentAPIProxyError && [401, 403, 404].includes(err.status)) {
            setMessages([]);
            setTurns({});
            setHistoryError('このセッションへのアクセス権限がありません。');
          } else {
            setHistoryError('セッションの履歴を読み込めませんでした。再接続しています…');
          }
        }
      } finally {
        if (!disposed) timer = setTimeout(refresh, 3000);
      }
    };
    void refresh();
    return () => {
      disposed = true;
      clearTimeout(timer);
    };
  }, [agentAPI, sessionId]);

  const loadedTurns = Object.entries(turns).sort(([left], [right]) => Number(left) - Number(right));
  const earliestTurn = loadedTurns.length ? Number(loadedTurns[0][0]) : 0;
  const loadEarlier = async () => {
    if (!transport?.acpSessionId || loadingEarlier || earliestTurn < 1) return;
    setLoadingEarlier(true);
    setEarlierError('');
    try {
      const turn = Math.max(0, earliestTurn - 1);
      const result = await agentAPI.getACPMessageHistory(sessionId, transport.acpSessionId, turn);
      setTurns(previous => ({ ...previous, [turn]: result.messages }));
    } catch {
      setEarlierError('以前の会話を読み込めませんでした。');
    } finally {
      setLoadingEarlier(false);
    }
  };

  const send = async () => {
    const content = draft.trim();
    if (!transport || !content || sending) return;
    setSending(true);
    setSendError('');
    try {
      if (transport.acpSessionId) {
        await agentAPI.sendACPPrompt(sessionId, transport.acpSessionId, [{ type: 'text', text: content }], Date.now());
      } else {
        await agentAPI.sendSessionMessage(sessionId, { content, type: 'user' });
      }
      setDraft('');
    } catch (err) {
      setSendError(err instanceof Error ? err.message : 'メッセージを送信できませんでした。');
    } finally {
      setSending(false);
    }
  };

  const visibleMessages = transport?.acpSessionId ? loadedTurns.flatMap(([, turn]) => turn) : messages;

  return (
    <section className="flex h-full min-h-0 flex-col bg-white dark:bg-gray-900 dark:text-gray-100"
      aria-labelledby="session-share-heading">
      <header className="border-b p-4">
        <h1 id="session-share-heading" className="font-semibold">共有セッション</h1>
        <p className="text-sm">{mode === 'read_only' ? 'Read only（閲覧のみ）' : 'Read write（閲覧とメッセージ送信）'}</p>
      </header>
      <div className="flex-1 overflow-auto p-4 space-y-4" aria-label="会話履歴">
        {historyError && <p role="alert">{historyError}</p>}
        {!transport && !historyError && <p role="status">会話を読み込み中…</p>}
        {transport && visibleMessages.length === 0 && <p>メッセージはまだありません。</p>}
        {transport?.acpSessionId && earliestTurn > 0 && (
          <button type="button" disabled={loadingEarlier} onClick={() => void loadEarlier()} className="text-blue-600 dark:text-blue-400">
            {loadingEarlier ? '読み込み中…' : '以前の会話を表示'}
          </button>
        )}
        {earlierError && <p role="alert">{earlierError}</p>}
        {visibleMessages.map((message, index) => (
          <article key={`${message.id}-${index}`} className="rounded-lg bg-gray-50 dark:bg-gray-800 p-3">
            <h2 className="text-sm font-medium">{message.role === 'user' ? 'ユーザー' : 'エージェント'}</h2>
            <p className="whitespace-pre-wrap break-words">{message.content}</p>
          </article>
        ))}
      </div>
      {mode === 'read_write' && transport && (
        <form className="border-t p-4 space-y-2" onSubmit={event => { event.preventDefault(); void send(); }}>
          <label className="block">
            メッセージ
            <textarea className="block w-full rounded border bg-transparent p-2" value={draft}
              disabled={sending} onChange={event => setDraft(event.target.value)} />
          </label>
          {sendError && <p role="alert">{sendError}</p>}
          <button type="submit" disabled={sending || !draft.trim()}
            className="rounded bg-blue-600 px-4 py-2 text-white disabled:opacity-50">送信</button>
        </form>
      )}
    </section>
  );
}
