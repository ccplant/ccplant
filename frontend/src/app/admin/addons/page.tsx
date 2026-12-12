'use client'

import { FormEvent, useEffect, useState } from 'react'
import { Boxes, Pencil, Plus, ShieldAlert, Trash2, X } from 'lucide-react'
import { createCurrentDeploymentAgentAPIProxyClient } from '@/lib/agentapi-proxy-client'
import type { AddonCapability, AddonTagPolicy, SystemAddon } from '@/types/addon'
import { SettingsPageHeader } from '@/components/settings'

const capabilities: AddonCapability[] = [
  'schedules.read', 'schedules.create', 'schedules.delete',
  'webhooks.read', 'webhooks.create', 'webhooks.delete',
  'session-profiles.read', 'workspaces.read',
]

type FormState = {
  name: string; displayName: string; description: string; publisher: string; iconURL: string
  uiOrigin: string; access: 'authenticated' | 'admin'; selectedCapabilities: AddonCapability[]
  requiredTags: string; visibleTagKeys: string; enabled: boolean
}

const emptyForm = (): FormState => ({
  name: '', displayName: '', description: '', publisher: '', iconURL: '', uiOrigin: '', access: 'authenticated',
  selectedCapabilities: [], requiredTags: '', visibleTagKeys: '', enabled: true,
})

function policyFromInputs(requiredInput: string, visibleInput: string): AddonTagPolicy | undefined {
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
  return Object.keys(required).length || visibleKeys.length ? { required, visible_keys: visibleKeys } : undefined
}

function formFromAddon(addon: SystemAddon): FormState {
  return {
    name: addon.name, displayName: addon.display_name, description: addon.description || '', publisher: addon.publisher || '',
    iconURL: addon.icon_url || '', uiOrigin: addon.ui_origin, access: addon.access,
    selectedCapabilities: [...addon.capabilities],
    requiredTags: Object.entries(addon.tag_policy?.required || {}).map(([key, value]) => `${key}=${value}`).join('\n'),
    visibleTagKeys: addon.tag_policy?.visible_keys?.join(', ') || '', enabled: addon.enabled,
  }
}

const inputClass = 'rounded-md border border-gray-300 bg-white px-3 py-2 text-sm text-gray-900 focus:border-blue-500 focus:outline-none focus:ring-1 focus:ring-blue-500 dark:border-gray-600 dark:bg-gray-900 dark:text-white'

export default function AdminAddonsPage() {
  const [addons, setAddons] = useState<SystemAddon[]>([])
  const [form, setForm] = useState<FormState>(emptyForm)
  const [editing, setEditing] = useState<string | null>(null)
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const load = async () => {
    const result = await createCurrentDeploymentAgentAPIProxyClient().listSystemAddons()
    setAddons(result.addons)
  }
  useEffect(() => { void load().catch(() => setError('system-wide addon を取得できませんでした')) }, [])

  const close = () => { setOpen(false); setEditing(null); setForm(emptyForm()); setError(null) }
  const edit = (addon: SystemAddon) => { setForm(formFromAddon(addon)); setEditing(addon.name); setOpen(true); setError(null) }
  const update = <K extends keyof FormState>(key: K, value: FormState[K]) => setForm((current) => ({ ...current, [key]: value }))

  const submit = async (event: FormEvent) => {
    event.preventDefault(); setBusy(true); setError(null)
    try {
      const payload = {
        name: form.name.trim(), display_name: form.displayName.trim(), description: form.description.trim(),
        publisher: form.publisher.trim(), icon_url: form.iconURL.trim(), ui_origin: form.uiOrigin.trim(), access: form.access,
        capabilities: form.selectedCapabilities, tag_policy: policyFromInputs(form.requiredTags, form.visibleTagKeys), enabled: form.enabled,
      }
      const api = createCurrentDeploymentAgentAPIProxyClient()
      if (editing) await api.updateSystemAddon(editing, payload)
      else await api.createSystemAddon(payload)
      await load(); close()
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : 'system-wide addon を保存できませんでした')
    } finally { setBusy(false) }
  }

  const remove = async (addon: SystemAddon) => {
    if (!window.confirm(`${addon.display_name} の登録を削除しますか？ 作成済みの Schedule / Webhook は削除されません。`)) return
    setBusy(true); setError(null)
    try { await createCurrentDeploymentAgentAPIProxyClient().deleteSystemAddon(addon.name); await load() }
    catch (reason) { setError(reason instanceof Error ? reason.message : 'system-wide addon を削除できませんでした') }
    finally { setBusy(false) }
  }

  return <>
    <SettingsPageHeader title="Addons" description="全ユーザーに提供する system-wide addon を管理します。" action={
      <button type="button" onClick={() => { if (open) close(); else setOpen(true) }} className="inline-flex items-center gap-2 rounded-md bg-blue-600 px-3 py-2 text-sm font-semibold text-white hover:bg-blue-700">
        {open ? <X className="h-4 w-4" /> : <Plus className="h-4 w-4" />}{open ? '閉じる' : 'Addonを登録'}
      </button>
    } />
    {error && <div role="alert" className="mb-5 rounded-lg border border-red-200 bg-red-50 p-4 text-sm text-red-700 dark:border-red-800 dark:bg-red-900/20 dark:text-red-300">{error}</div>}
    {open && <form onSubmit={submit} className="mb-8 space-y-5 rounded-lg border border-gray-200 bg-white p-5 shadow-sm dark:border-gray-700 dark:bg-gray-900">
      <div className="flex gap-3 rounded-md border border-amber-300 bg-amber-50 p-3 text-xs leading-5 text-amber-950 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-100"><ShieldAlert className="mt-0.5 h-4 w-4 shrink-0" /><p>addon は外部コードです。信頼できる HTTPS origin と必要最小限の権限だけを登録してください。認証情報や secret は addon へ渡されません。</p></div>
      <div className="grid gap-4 md:grid-cols-2">
        <label className="grid gap-1 text-sm">名前<input required disabled={Boolean(editing)} pattern="[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?" value={form.name} onChange={(e) => update('name', e.target.value)} placeholder="repository-review" className={inputClass} /></label>
        <label className="grid gap-1 text-sm">表示名<input required maxLength={120} value={form.displayName} onChange={(e) => update('displayName', e.target.value)} className={inputClass} /></label>
        <label className="grid gap-1 text-sm">UI origin<input required type="url" value={form.uiOrigin} onChange={(e) => update('uiOrigin', e.target.value)} placeholder="https://review.addons.example.net" className={inputClass} /></label>
        <label className="grid gap-1 text-sm">公開範囲<select value={form.access} onChange={(e) => update('access', e.target.value as FormState['access'])} className={inputClass}><option value="authenticated">全ユーザー</option><option value="admin">管理者のみ</option></select></label>
        <label className="grid gap-1 text-sm">提供元<input maxLength={120} value={form.publisher} onChange={(e) => update('publisher', e.target.value)} className={inputClass} /></label>
        <label className="grid gap-1 text-sm">Icon path（任意）<input value={form.iconURL} onChange={(e) => update('iconURL', e.target.value)} placeholder="/assets/addons/review.svg" className={inputClass} /></label>
      </div>
      <label className="grid gap-1 text-sm">説明<textarea maxLength={2000} rows={2} value={form.description} onChange={(e) => update('description', e.target.value)} className={inputClass} /></label>
      <fieldset><legend className="text-sm font-medium">許可する操作</legend><div className="mt-2 flex flex-wrap gap-2">{capabilities.map((capability) => <label key={capability} className="flex items-center gap-2 rounded-full border border-gray-300 px-3 py-1.5 text-xs dark:border-gray-700"><input type="checkbox" checked={form.selectedCapabilities.includes(capability)} onChange={(event) => update('selectedCapabilities', event.target.checked ? [...form.selectedCapabilities, capability] : form.selectedCapabilities.filter((item) => item !== capability))} />{capability}</label>)}</div></fieldset>
      <fieldset className="grid gap-3 rounded-md border border-gray-300 p-3 dark:border-gray-700"><legend className="px-1 text-sm font-medium">addon に見せるタグ（任意）</legend><div className="grid gap-3 md:grid-cols-2">
        <label className="grid gap-1 text-xs">固定タグ（1行に key=value）<textarea rows={3} value={form.requiredTags} onChange={(e) => update('requiredTags', e.target.value)} className={`${inputClass} font-mono`} /></label>
        <label className="grid gap-1 text-xs">表示可能なタグキー（カンマ区切り）<textarea rows={3} value={form.visibleTagKeys} onChange={(e) => update('visibleTagKeys', e.target.value)} className={`${inputClass} font-mono`} /></label>
      </div></fieldset>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={form.enabled} onChange={(e) => update('enabled', e.target.checked)} />有効</label>
      <div className="flex justify-end gap-2"><button type="button" onClick={close} className="rounded-md border border-gray-300 px-4 py-2 text-sm dark:border-gray-600">キャンセル</button><button disabled={busy} className="rounded-md bg-blue-600 px-4 py-2 text-sm font-semibold text-white disabled:opacity-50">{busy ? '保存中…' : editing ? '変更を保存' : '登録する'}</button></div>
    </form>}
    <div className="overflow-hidden rounded-lg border border-gray-200 bg-white dark:border-gray-700 dark:bg-gray-900">
      {addons.length === 0 ? <div className="py-14 text-center"><Boxes className="mx-auto h-8 w-8 text-gray-400" /><p className="mt-3 text-sm text-gray-500">Admin が登録した addon はありません</p><p className="mt-1 text-xs text-gray-400">deployment config の addon はこの一覧では編集できません。</p></div>
        : <div className="divide-y divide-gray-200 dark:divide-gray-700">{addons.map((addon) => <article key={addon.name} className="flex flex-wrap items-center justify-between gap-4 p-5"><div className="min-w-0"><div className="flex items-center gap-2"><h2 className="font-semibold text-gray-900 dark:text-white">{addon.display_name}</h2><span className={`rounded-full px-2 py-0.5 text-xs ${addon.enabled ? 'bg-emerald-100 text-emerald-700 dark:bg-emerald-950 dark:text-emerald-300' : 'bg-gray-100 text-gray-500 dark:bg-gray-800'}`}>{addon.enabled ? '有効' : '無効'}</span><span className="rounded-full bg-blue-50 px-2 py-0.5 text-xs text-blue-700 dark:bg-blue-950 dark:text-blue-300">{addon.access === 'admin' ? '管理者のみ' : '全ユーザー'}</span></div><p className="mt-1 truncate text-xs text-gray-500">{addon.name} · {addon.ui_origin}</p></div><div className="flex gap-1"><button type="button" onClick={() => edit(addon)} aria-label={`${addon.display_name}を編集`} className="rounded p-2 text-gray-500 hover:bg-gray-100 dark:hover:bg-gray-800"><Pencil className="h-4 w-4" /></button><button type="button" disabled={busy} onClick={() => void remove(addon)} aria-label={`${addon.display_name}を削除`} className="rounded p-2 text-gray-500 hover:bg-red-50 hover:text-red-700 disabled:opacity-50 dark:hover:bg-red-950/40"><Trash2 className="h-4 w-4" /></button></div></article>)}</div>}
    </div>
  </>
}
