'use client'

import { FormEvent, useEffect, useState } from 'react'
import { Plus, ShieldAlert, Trash2 } from 'lucide-react'
import { createCurrentDeploymentAgentAPIProxyClient } from '@/lib/agentapi-proxy-client'
import type { AddonCapability, AddonTagPolicy, TeamAddon } from '@/types/addon'

const capabilities: AddonCapability[] = [
  'schedules.read', 'schedules.create', 'schedules.delete',
  'webhooks.read', 'webhooks.create', 'webhooks.delete',
  'session-profiles.read', 'workspaces.read',
]

function parseTagPolicy(requiredInput: string, visibleInput: string): AddonTagPolicy | undefined {
  const required: Record<string, string> = {}
  for (const line of requiredInput.split('\n').map((item) => item.trim()).filter(Boolean)) {
    const separator = line.indexOf('=')
    if (separator < 1) throw new Error(`固定タグ「${line}」は key=value 形式で入力してください`)
    const key = line.slice(0, separator).trim()
    if (key in required) throw new Error(`固定タグ「${key}」が重複しています`)
    required[key] = line.slice(separator + 1).trim()
  }
  const visibleKeys = visibleInput.split(/[\n,]/).map((item) => item.trim()).filter(Boolean)
  if (new Set(visibleKeys).size !== visibleKeys.length) throw new Error('表示可能なタグキーが重複しています')
  if (Object.keys(required).length === 0 && visibleKeys.length === 0) return undefined
  return { required, visible_keys: visibleKeys }
}

export default function TeamAddonManager({ onChanged }: { onChanged: () => void }) {
  const [teams, setTeams] = useState<string[]>([])
  const [addons, setAddons] = useState<TeamAddon[]>([])
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [teamID, setTeamID] = useState('')
  const [displayName, setDisplayName] = useState('')
  const [description, setDescription] = useState('')
  const [uiOrigin, setUIOrigin] = useState('')
  const [selectedCapabilities, setSelectedCapabilities] = useState<AddonCapability[]>([])
  const [requiredTags, setRequiredTags] = useState('')
  const [visibleTagKeys, setVisibleTagKeys] = useState('')

  const load = async () => {
    const api = createCurrentDeploymentAgentAPIProxyClient()
    const [user, registered] = await Promise.all([api.getUserInfo(), api.listTeamAddons()])
    setTeams(user.teams)
    setTeamID((current) => current || user.teams[0] || '')
    setAddons(registered.addons)
  }

  useEffect(() => {
    void load().catch((reason) => setError(reason instanceof Error ? reason.message : 'チーム addon を取得できませんでした'))
  }, [])

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      await createCurrentDeploymentAgentAPIProxyClient().createTeamAddon({
        team_id: teamID, display_name: displayName, description, ui_origin: uiOrigin, capabilities: selectedCapabilities,
        tag_policy: parseTagPolicy(requiredTags, visibleTagKeys),
      })
      setDisplayName('')
      setDescription('')
      setUIOrigin('')
      setSelectedCapabilities([])
      setRequiredTags('')
      setVisibleTagKeys('')
      setOpen(false)
      await load()
      onChanged()
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : 'チーム addon を作成できませんでした')
    } finally {
      setBusy(false)
    }
  }

  const remove = async (addon: TeamAddon) => {
    if (!window.confirm(`${addon.display_name} の登録を削除しますか？ 作成済みの Schedule / Webhook は削除されません。`)) return
    setBusy(true)
    setError(null)
    try {
      await createCurrentDeploymentAgentAPIProxyClient().deleteTeamAddon(addon.id)
      await load()
      onChanged()
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : 'チーム addon を削除できませんでした')
    } finally {
      setBusy(false)
    }
  }

  if (teams.length === 0 && addons.length === 0) return null

  return (
    <section className="mb-10 border border-slate-300 bg-white dark:border-slate-700 dark:bg-slate-900" aria-labelledby="team-addons-heading">
      <div className="flex flex-wrap items-center justify-between gap-4 border-b border-slate-200 px-5 py-4 dark:border-slate-800">
        <div>
          <h2 id="team-addons-heading" className="font-semibold text-slate-950 dark:text-white">チーム addon</h2>
          <p className="mt-1 text-xs text-slate-500">登録した UI はチームの scope だけで動作します。</p>
        </div>
        {teams.length > 0 && <button type="button" onClick={() => setOpen((value) => !value)} className="inline-flex items-center gap-2 rounded-md bg-teal-800 px-3 py-2 text-sm font-medium text-white hover:bg-teal-700"><Plus className="h-4 w-4" />登録</button>}
      </div>
      {error && <div role="alert" className="border-b border-red-200 bg-red-50 px-5 py-3 text-sm text-red-900 dark:border-red-900 dark:bg-red-950/40 dark:text-red-100">{error}</div>}
      {open && <form onSubmit={submit} className="grid gap-4 border-b border-slate-200 bg-slate-50 p-5 dark:border-slate-800 dark:bg-slate-950/50">
        <div className="flex gap-3 rounded-md border border-amber-300 bg-amber-50 p-3 text-xs leading-5 text-amber-950 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-100"><ShieldAlert className="mt-0.5 h-4 w-4 shrink-0" /><p>addon は外部コードです。信頼できる HTTPS origin だけを登録し、必要最小限の権限を選んでください。認証情報や secret は addon へ渡されません。</p></div>
        <label className="grid gap-1 text-sm text-slate-700 dark:text-slate-200">チーム<select required value={teamID} onChange={(event) => setTeamID(event.target.value)} className="rounded-md border border-slate-300 bg-white px-3 py-2 dark:border-slate-700 dark:bg-slate-900">{teams.map((team) => <option key={team} value={team}>{team}</option>)}</select></label>
        <div className="grid gap-4 sm:grid-cols-2">
          <label className="grid gap-1 text-sm text-slate-700 dark:text-slate-200">表示名<input required maxLength={120} value={displayName} onChange={(event) => setDisplayName(event.target.value)} className="rounded-md border border-slate-300 bg-white px-3 py-2 dark:border-slate-700 dark:bg-slate-900" /></label>
          <label className="grid gap-1 text-sm text-slate-700 dark:text-slate-200">UI origin<input required type="url" placeholder="https://review.addons.example.net" value={uiOrigin} onChange={(event) => setUIOrigin(event.target.value)} className="rounded-md border border-slate-300 bg-white px-3 py-2 dark:border-slate-700 dark:bg-slate-900" /></label>
        </div>
        <label className="grid gap-1 text-sm text-slate-700 dark:text-slate-200">説明<textarea maxLength={2000} rows={2} value={description} onChange={(event) => setDescription(event.target.value)} className="rounded-md border border-slate-300 bg-white px-3 py-2 dark:border-slate-700 dark:bg-slate-900" /></label>
        <fieldset><legend className="text-sm text-slate-700 dark:text-slate-200">許可する操作</legend><div className="mt-2 flex flex-wrap gap-2">{capabilities.map((capability) => <label key={capability} className="flex items-center gap-2 rounded-full border border-slate-300 px-3 py-1.5 text-xs text-slate-700 dark:border-slate-700 dark:text-slate-200"><input type="checkbox" checked={selectedCapabilities.includes(capability)} onChange={(event) => setSelectedCapabilities((current) => event.target.checked ? [...current, capability] : current.filter((item) => item !== capability))} />{capability}</label>)}</div></fieldset>
        <fieldset className="grid gap-3 rounded-md border border-slate-300 p-3 dark:border-slate-700"><legend className="px-1 text-sm text-slate-700 dark:text-slate-200">addon に見せるタグ（任意）</legend>
          <p className="text-xs leading-5 text-slate-500">固定タグに一致するリソースだけを対象にします。表示可能なキー以外のタグは addon へ返しません。</p>
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="grid gap-1 text-xs text-slate-700 dark:text-slate-200">固定タグ（1行に key=value）<textarea rows={3} placeholder={'environment=staging\nservice=review'} value={requiredTags} onChange={(event) => setRequiredTags(event.target.value)} className="rounded-md border border-slate-300 bg-white px-3 py-2 font-mono dark:border-slate-700 dark:bg-slate-900" /></label>
            <label className="grid gap-1 text-xs text-slate-700 dark:text-slate-200">表示可能なタグキー（カンマ区切り）<textarea rows={3} placeholder="environment, repository" value={visibleTagKeys} onChange={(event) => setVisibleTagKeys(event.target.value)} className="rounded-md border border-slate-300 bg-white px-3 py-2 font-mono dark:border-slate-700 dark:bg-slate-900" /></label>
          </div>
        </fieldset>
        <div className="flex justify-end gap-2"><button type="button" onClick={() => setOpen(false)} className="rounded-md border border-slate-300 px-4 py-2 text-sm dark:border-slate-700">キャンセル</button><button disabled={busy} className="rounded-md bg-teal-800 px-4 py-2 text-sm font-medium text-white disabled:opacity-50">{busy ? '登録中…' : '登録する'}</button></div>
      </form>}
      {addons.length > 0 && <div className="divide-y divide-slate-200 dark:divide-slate-800">{addons.map((addon) => <div key={addon.id} className="flex items-center justify-between gap-4 px-5 py-3"><div className="min-w-0"><p className="truncate text-sm font-medium text-slate-900 dark:text-white">{addon.display_name}</p><p className="truncate text-xs text-slate-500">{addon.team_id} · {addon.ui_origin}</p>{addon.tag_policy && <p className="mt-1 truncate text-xs text-teal-700 dark:text-teal-300">固定タグ {Object.entries(addon.tag_policy.required || {}).map(([key, value]) => `${key}=${value}`).join(', ') || 'なし'} · 表示 {addon.tag_policy.visible_keys?.join(', ') || 'なし'}</p>}</div><button type="button" disabled={busy} onClick={() => void remove(addon)} aria-label={`${addon.display_name}を削除`} className="rounded p-2 text-slate-500 hover:bg-red-50 hover:text-red-700 disabled:opacity-50 dark:hover:bg-red-950/40"><Trash2 className="h-4 w-4" /></button></div>)}</div>}
    </section>
  )
}
