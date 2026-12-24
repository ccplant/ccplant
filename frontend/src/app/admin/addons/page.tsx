'use client'

import { FormEvent, useEffect, useState } from 'react'
import { Boxes, Pencil, Plus, ShieldAlert, Trash2, X } from 'lucide-react'
import { createCurrentDeploymentAgentAPIProxyClient } from '@/lib/agentapi-proxy-client'
import type { AddonPermissionManifest, SystemAddon } from '@/types/addon'
import { SettingsPageHeader } from '@/components/settings'

type FormState = {
  name: string; displayName: string; description: string; publisher: string; iconURL: string
  uiOrigin: string; access: 'authenticated' | 'admin'; enabled: boolean
}

const emptyForm = (): FormState => ({
  name: '', displayName: '', description: '', publisher: '', iconURL: '', uiOrigin: '', access: 'authenticated',
  enabled: true,
})

function approvalMessage(manifest: AddonPermissionManifest): string {
  const policy = manifest.permissions.tag_policy
  const required = Object.entries(policy?.required || {}).map(([key, value]) => `${key}=${value}`).join(', ') || 'なし'
  const visible = policy?.visible_keys?.join(', ') || 'なし'
  return `addon が要求している権限を承認しますか？\n\n操作:\n${manifest.permissions.capabilities.join('\n') || 'なし'}\n\n固定タグ: ${required}\n表示可能タグ: ${visible}`
}

function formFromAddon(addon: SystemAddon): FormState {
  return {
    name: addon.name, displayName: addon.display_name, description: addon.description || '', publisher: addon.publisher || '',
    iconURL: addon.icon_url || '', uiOrigin: addon.ui_origin, access: addon.access,
    enabled: addon.enabled,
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
      const api = createCurrentDeploymentAgentAPIProxyClient()
      const manifest = await api.discoverSystemAddonManifest(form.uiOrigin.trim())
      if (!window.confirm(approvalMessage(manifest))) return
      const payload = {
        name: form.name.trim(), display_name: form.displayName.trim(), description: form.description.trim(),
        publisher: form.publisher.trim(), icon_url: form.iconURL.trim(), ui_origin: form.uiOrigin.trim(), access: form.access,
        manifest_digest: manifest.digest, enabled: form.enabled,
      }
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
      <div className="flex gap-3 rounded-md border border-amber-300 bg-amber-50 p-3 text-xs leading-5 text-amber-950 dark:border-amber-800 dark:bg-amber-950/30 dark:text-amber-100"><ShieldAlert className="mt-0.5 h-4 w-4 shrink-0" /><p>登録時に addon の permission manifest を取得し、要求された操作とタグを確認して承認します。宣言が変わると再承認するまで実行されません。</p></div>
      <div className="grid gap-4 md:grid-cols-2">
        <label className="grid gap-1 text-sm">名前<input required disabled={Boolean(editing)} pattern="[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?" value={form.name} onChange={(e) => update('name', e.target.value)} placeholder="repository-review" className={inputClass} /></label>
        <label className="grid gap-1 text-sm">表示名<input required maxLength={120} value={form.displayName} onChange={(e) => update('displayName', e.target.value)} className={inputClass} /></label>
        <label className="grid gap-1 text-sm">UI origin<input required type="url" value={form.uiOrigin} onChange={(e) => update('uiOrigin', e.target.value)} placeholder="https://review.addons.example.net" className={inputClass} /></label>
        <label className="grid gap-1 text-sm">公開範囲<select value={form.access} onChange={(e) => update('access', e.target.value as FormState['access'])} className={inputClass}><option value="authenticated">全ユーザー</option><option value="admin">管理者のみ</option></select></label>
        <label className="grid gap-1 text-sm">提供元<input maxLength={120} value={form.publisher} onChange={(e) => update('publisher', e.target.value)} className={inputClass} /></label>
        <label className="grid gap-1 text-sm">Icon path（任意）<input value={form.iconURL} onChange={(e) => update('iconURL', e.target.value)} placeholder="/assets/addons/review.svg" className={inputClass} /></label>
      </div>
      <label className="grid gap-1 text-sm">説明<textarea maxLength={2000} rows={2} value={form.description} onChange={(e) => update('description', e.target.value)} className={inputClass} /></label>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={form.enabled} onChange={(e) => update('enabled', e.target.checked)} />有効</label>
      <div className="flex justify-end gap-2"><button type="button" onClick={close} className="rounded-md border border-gray-300 px-4 py-2 text-sm dark:border-gray-600">キャンセル</button><button disabled={busy} className="rounded-md bg-blue-600 px-4 py-2 text-sm font-semibold text-white disabled:opacity-50">{busy ? '保存中…' : editing ? '変更を保存' : '登録する'}</button></div>
    </form>}
    <div className="overflow-hidden rounded-lg border border-gray-200 bg-white dark:border-gray-700 dark:bg-gray-900">
      {addons.length === 0 ? <div className="py-14 text-center"><Boxes className="mx-auto h-8 w-8 text-gray-400" /><p className="mt-3 text-sm text-gray-500">Admin が登録した addon はありません</p><p className="mt-1 text-xs text-gray-400">deployment config の addon はこの一覧では編集できません。</p></div>
        : <div className="divide-y divide-gray-200 dark:divide-gray-700">{addons.map((addon) => <article key={addon.name} className="flex flex-wrap items-center justify-between gap-4 p-5"><div className="min-w-0"><div className="flex items-center gap-2"><h2 className="font-semibold text-gray-900 dark:text-white">{addon.display_name}</h2><span className={`rounded-full px-2 py-0.5 text-xs ${addon.enabled ? 'bg-emerald-100 text-emerald-700 dark:bg-emerald-950 dark:text-emerald-300' : 'bg-gray-100 text-gray-500 dark:bg-gray-800'}`}>{addon.enabled ? '有効' : '無効'}</span><span className="rounded-full bg-blue-50 px-2 py-0.5 text-xs text-blue-700 dark:bg-blue-950 dark:text-blue-300">{addon.access === 'admin' ? '管理者のみ' : '全ユーザー'}</span></div><p className="mt-1 truncate text-xs text-gray-500">{addon.name} · {addon.ui_origin}</p><p className="mt-1 truncate text-xs text-teal-700 dark:text-teal-300">権限 {addon.capabilities.join(', ') || 'なし'}</p></div><div className="flex gap-1"><button type="button" onClick={() => edit(addon)} aria-label={`${addon.display_name}を編集・再承認`} className="rounded p-2 text-gray-500 hover:bg-gray-100 dark:hover:bg-gray-800"><Pencil className="h-4 w-4" /></button><button type="button" disabled={busy} onClick={() => void remove(addon)} aria-label={`${addon.display_name}を削除`} className="rounded p-2 text-gray-500 hover:bg-red-50 hover:text-red-700 disabled:opacity-50 dark:hover:bg-red-950/40"><Trash2 className="h-4 w-4" /></button></div></article>)}</div>}
    </div>
  </>
}
