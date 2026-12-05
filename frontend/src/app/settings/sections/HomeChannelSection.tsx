'use client'

import { useEffect, useState } from 'react'
import { Check, Copy, Link2, MessageCircle, ShieldCheck, Unplug } from 'lucide-react'
import { SettingsPageHeader } from '@/components/settings'
import { createAgentAPIProxyClientFromStorage } from '@/lib/agentapi-proxy-client'
import { useSettingsScope } from '../SettingsScopeContext'

type Challenge = { code: string; workspaceId: string; expiresAt: number }

export function HomeChannelSection() {
  const { settings, scopeId, update } = useSettingsScope()
  const [challenge, setChallenge] = useState<Challenge | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [copied, setCopied] = useState(false)
  const identity = settings.slack_identity
  const verified = identity?.assurance === 'dm_verified' && identity.connection_id === 'managed'

  useEffect(() => {
    if (!challenge || verified) return
    const timer = window.setInterval(async () => {
      if (Date.now() >= challenge.expiresAt) {
        window.clearInterval(timer)
        setChallenge(null)
        setError('連携コードの有効期限が切れました。新しいコードを発行してください。')
        return
      }
      try {
        const latest = await createAgentAPIProxyClientFromStorage().getSettings(scopeId)
        if (latest.slack_identity?.assurance === 'dm_verified') window.location.reload()
      } catch { /* keep polling while the page remains authenticated */ }
    }, 2000)
    return () => window.clearInterval(timer)
  }, [challenge, scopeId, verified])

  const begin = async () => {
    setBusy(true); setError('')
    try {
      const result = await createAgentAPIProxyClientFromStorage().beginSlackIdentityChallenge(scopeId)
      setChallenge({ code: result.code, workspaceId: result.workspace_id, expiresAt: Date.now() + result.expires_in_seconds * 1000 })
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Slack連携を開始できませんでした')
    } finally { setBusy(false) }
  }

  const copyCommand = async () => {
    if (!challenge) return
    await navigator.clipboard.writeText(`link ${challenge.code}`)
    setCopied(true)
    window.setTimeout(() => setCopied(false), 1800)
  }

  const unlink = async () => {
    if (!confirm('Slackアカウントとの紐付けを解除しますか？ ホームチャンネルからセッションを操作できなくなります。')) return
    setBusy(true); setError('')
    try {
      await createAgentAPIProxyClientFromStorage().clearSlackIdentity(scopeId)
      window.location.reload()
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Slack連携を解除できませんでした')
      setBusy(false)
    }
  }

  return <>
    <SettingsPageHeader title="ホームチャンネル" description="本人確認したSlackアカウントから、個人セッションを作成・操作します。" />

    <section className="overflow-hidden rounded-xl border border-gray-200 bg-white dark:border-gray-700 dark:bg-gray-900">
      <div className="grid gap-0 md:grid-cols-[13rem_1fr]">
        <div className="border-b border-gray-200 bg-slate-950 p-5 text-white md:border-b-0 md:border-r dark:border-gray-700">
          <MessageCircle className="h-7 w-7 text-sky-300" />
          <h2 className="mt-4 font-semibold">Slack identity</h2>
          <p className="mt-2 text-sm leading-6 text-slate-300">DMイベントからSlackユーザーを取得し、現在のCCPlantユーザーへ紐付けます。</p>
        </div>

        <div className="p-5 sm:p-6">
          {verified ? <div className="space-y-5">
            <div className="flex items-start gap-3">
              <span className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-emerald-100 text-emerald-700 dark:bg-emerald-950 dark:text-emerald-300"><ShieldCheck className="h-4 w-4" /></span>
              <div><h3 className="font-medium text-gray-950 dark:text-white">本人確認済み</h3><p className="mt-1 text-sm text-gray-600 dark:text-gray-300">Workspace <code>{identity.workspace_id}</code> の <code>{identity.member_id}</code></p></div>
            </div>

            <div className="border-l-2 border-gray-200 pl-4 dark:border-gray-700">
              <label className="flex cursor-pointer items-start justify-between gap-4">
                <span><span className="block text-sm font-medium text-gray-950 dark:text-white">個人セッションの操作を許可</span><span className="mt-1 block text-sm text-gray-500 dark:text-gray-400">DM直下の投稿でセッションを作り、同じスレッドから追加指示や停止ができます。</span></span>
                <input type="checkbox" checked={settings.slack_home_channel_enabled === true} onChange={(event) => update({ slack_home_channel_enabled: event.target.checked })} className="mt-1 h-5 w-5 rounded border-gray-300 text-blue-600 focus:ring-blue-500" />
              </label>
            </div>

            <button type="button" onClick={unlink} disabled={busy} className="inline-flex items-center gap-2 rounded-md border border-red-200 px-3 py-2 text-sm font-medium text-red-700 hover:bg-red-50 disabled:opacity-50 dark:border-red-900 dark:text-red-300 dark:hover:bg-red-950/30"><Unplug className="h-4 w-4" />紐付けを解除</button>
          </div> : challenge ? <div className="space-y-5">
            <div className="flex items-start gap-3"><span className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-blue-100 text-blue-700 dark:bg-blue-950 dark:text-blue-300"><Link2 className="h-4 w-4" /></span><div><h3 className="font-medium text-gray-950 dark:text-white">Slack DMで連携を完了</h3><p className="mt-1 text-sm text-gray-600 dark:text-gray-300">managed BotとのDMを開き、次のコマンドを送信してください。Slack User IDの入力は不要です。</p></div></div>
            <button type="button" onClick={copyCommand} className="group flex w-full items-center justify-between gap-4 rounded-lg border border-blue-200 bg-blue-50 px-4 py-3 text-left dark:border-blue-900 dark:bg-blue-950/30">
              <code className="break-all text-base font-semibold tracking-wide text-blue-950 dark:text-blue-100">link {challenge.code}</code>
              <span className="shrink-0 text-blue-700 dark:text-blue-300">{copied ? <Check className="h-5 w-5" /> : <Copy className="h-5 w-5" />}</span>
            </button>
            <p className="text-xs text-gray-500">Workspace: {challenge.workspaceId}・10分間有効・一度だけ使用できます。この画面は連携完了を自動で検知します。</p>
            <button type="button" onClick={begin} disabled={busy} className="text-sm font-medium text-blue-700 underline disabled:opacity-50 dark:text-blue-300">新しいコードを発行</button>
          </div> : <div className="space-y-5">
            <div><h3 className="font-medium text-gray-950 dark:text-white">Slackアカウントを本人確認</h3><p className="mt-2 max-w-2xl text-sm leading-6 text-gray-600 dark:text-gray-300">CCPlantで発行したコードをmanaged BotのDMへ送ります。Slackから届いた認証済みイベントを使うため、User IDを入力する必要はありません。</p></div>
            <button type="button" onClick={begin} disabled={busy} className="inline-flex items-center gap-2 rounded-md bg-blue-600 px-4 py-2 text-sm font-medium text-white hover:bg-blue-700 disabled:opacity-50"><Link2 className="h-4 w-4" />{busy ? 'コードを発行中…' : 'Slackとの紐付けを開始'}</button>
          </div>}
          {error && <p role="alert" className="mt-4 text-sm text-red-600 dark:text-red-400">{error}</p>}
        </div>
      </div>
    </section>
  </>
}
