'use client';

import { useState } from 'react';
import { AgentAPIProxyClient } from '../../lib/agentapi-proxy-client';
import { SessionShareMode, ShareStatus } from '../../types/share';

interface ShareSessionButtonProps {
  sessionId: string;
  agentAPI: AgentAPIProxyClient;
}

export default function ShareSessionButton({ sessionId, agentAPI }: ShareSessionButtonProps) {
  const [isOpen, setIsOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [share, setShare] = useState<ShareStatus | null>(null);
  const [mode, setMode] = useState<SessionShareMode>('read_only');
  const [teamID, setTeamID] = useState('');
  const [teams, setTeams] = useState<Array<{ id: string; name: string }>>([]);
  const [error, setError] = useState('');
  const [copied, setCopied] = useState(false);

  const run = async (operation: () => Promise<void>) => {
    setBusy(true);
    setError('');
    try {
      await operation();
    } catch (err) {
      setError(err instanceof Error ? err.message : '共有設定の操作に失敗しました。');
    } finally {
      setBusy(false);
    }
  };

  const open = () => {
    setIsOpen(true);
    setLoaded(false);
    setCopied(false);
    void run(async () => {
      const [status, user] = await Promise.all([
        agentAPI.getShareStatus(sessionId),
        agentAPI.getUserInfo(),
      ]);
      setShare(status);
      setMode(status?.mode || 'read_only');
      setTeamID(status?.team_id || '');
      setTeams(user.teams.map(id => ({
        id,
        name: user.team_principals?.find(team => team.team_id === id)?.name || id,
      })));
      setLoaded(true);
    });
  };

  const sharedURL = share?.mode && !share.is_expired
    ? new URL(share.share_url, window.location.origin).href
    : '';

  return (
    <>
      <button
        type="button"
        onClick={open}
        className="p-2 text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200 hover:bg-gray-100 dark:hover:bg-gray-800 rounded-md"
        title="セッションを共有"
        aria-label="セッションを共有"
      >
        <svg className="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
          <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M8.684 13.342C8.886 12.938 9 12.482 9 12c0-.482-.114-.938-.316-1.342m0 2.684a3 3 0 110-2.684m0 2.684l6.632 3.316m-6.632-6l6.632-3.316m0 0a3 3 0 105.367-2.684 3 3 0 00-5.367 2.684zm0 9.316a3 3 0 105.368 2.684 3 3 0 00-5.368-2.684z" />
        </svg>
      </button>
      {isOpen && (
        <div className="fixed inset-0 bg-black/50 flex items-center justify-center z-50 p-4"
          onClick={event => { if (!busy && event.target === event.currentTarget) setIsOpen(false); }}>
          <section role="dialog" aria-modal="true" aria-labelledby="session-share-title"
            className="bg-white dark:bg-gray-800 rounded-lg shadow-xl max-w-md w-full p-6 space-y-4">
            <div className="flex justify-between items-center">
              <h2 id="session-share-title" className="text-lg font-semibold">セッションを共有</h2>
              <button type="button" disabled={busy} onClick={() => setIsOpen(false)}>閉じる</button>
            </div>
            {error && <p role="alert" className="text-sm text-red-600 dark:text-red-400">{error}</p>}
            {busy && <p role="status">処理中…</p>}
            {loaded && (
              <form className="space-y-4" onSubmit={event => {
                event.preventDefault();
                void run(async () => {
                  setShare(await agentAPI.createShare(sessionId, { mode, team_id: teamID }));
                  setCopied(false);
                });
              }}>
                <fieldset disabled={busy} className="space-y-3">
                  <label className="block">
                    権限
                    <select className="block w-full rounded border p-2 bg-transparent"
                      value={mode} onChange={event => setMode(event.target.value === 'read_write' ? 'read_write' : 'read_only')}>
                      <option value="read_only">Read only（閲覧のみ）</option>
                      <option value="read_write">Read write（閲覧とメッセージ送信）</option>
                    </select>
                  </label>
                  <label className="block">
                    公開先
                    <select className="block w-full rounded border p-2 bg-transparent"
                      value={teamID} onChange={event => setTeamID(event.target.value)}>
                      <option value="">ログイン済みの全ユーザー</option>
                      {teamID && !teams.some(team => team.id === teamID) && <option value={teamID} disabled>{teamID}</option>}
                      {teams.map(team => <option key={team.id} value={team.id}>{team.name}</option>)}
                    </select>
                  </label>
                  <button type="submit" className="rounded bg-blue-600 px-4 py-2 text-white">共有設定を保存</button>
                </fieldset>
                {share && (
                  <>
                    {sharedURL && (
                      <div className="space-y-2">
                        <label className="block">
                          共有 URL
                          <input readOnly value={sharedURL} className="block w-full rounded border p-2 bg-transparent" />
                        </label>
                        <button type="button" disabled={busy} onClick={() => void run(async () => {
                          await navigator.clipboard.writeText(sharedURL);
                          setCopied(true);
                        })}>{copied ? 'コピー済み' : 'コピー'}</button>
                      </div>
                    )}
                    {share.expires_at && <p className="text-sm">有効期限 {new Date(share.expires_at).toLocaleString('ja-JP')}</p>}
                    <button type="button" disabled={busy} className="text-red-600" onClick={() => void run(async () => {
                      await agentAPI.revokeShare(sessionId);
                      setShare(null);
                    })}>共有を取り消す</button>
                  </>
                )}
              </form>
            )}
          </section>
        </div>
      )}
    </>
  );
}
