'use client'

import { useCallback, useEffect, useState } from 'react'
import { KeyRound, Plus, X } from 'lucide-react'
import { SettingsPageHeader } from '@/components/settings'
import { createAgentAPIProxyClientFromStorage } from '@/lib/agentapi-proxy-client'
import { formatSecretTarget } from '@/components/settings/secretTargets'
import type { SecretBinding, SecretProjection, SettingsSecret } from '@/types/settings'
import { useSettingsScope } from '../SettingsScopeContext'

export type SecretEntry = { key: string; value: string; type: 'unset' | 'env' | 'file' | 'kv'; target: string; permissions: '0400' | '0600' }
export type SecretValueEdit = { key: string; value: string; existing: boolean; deleted: boolean }
const emptyEntry = (): SecretEntry => ({ key: '', value: '', type: 'unset', target: '', permissions: '0600' })
const emptyValueEdit = (): SecretValueEdit => ({ key: '', value: '', existing: false, deleted: false })
const parseTags = (input: string) => [...new Set(input.split(',').map(tag => tag.trim()).filter(Boolean))]
const entryKey = (entry: SecretEntry) => entry.type === 'kv' ? entry.key.trim() : entry.target.trim()

export const buildSecretPayload = (name: string, entries: SecretEntry[]) => {
  const projections: SecretProjection[] = []
  for (const entry of entries) {
    const key = entryKey(entry)
    if (entry.type === 'env') projections.push({ key, type: 'env', env_name: entry.target.trim() })
    if (entry.type === 'file') projections.push({ key, type: 'file', path: entry.target.trim(), permissions: entry.permissions })
  }
  return {
    name: name.trim(),
    values: Object.fromEntries(entries.map(entry => [entryKey(entry), entry.value])),
    projections,
  }
}

export const buildSecretValuePatch = (entries: SecretValueEdit[]) => {
  const values: Record<string, string | null> = {}
  for (const entry of entries) {
    const key = entry.key.trim()
    if (!key) continue
    if (entry.deleted) values[key] = null
    else if (entry.value) values[key] = entry.value
  }
  return values
}

export function secretUses(secret: SettingsSecret, bindings: SecretBinding[] = []) {
  const targets = bindings.filter(b => b.secret_id === secret.id)
  const projections = (secret.projections ?? []).map(p => ({
    kind: p.type, name: (p.type === 'env' ? p.env_name : p.path) || p.key,
    secret_id: secret.id, key: p.key,
  }))
  return [...new Set([...targets, ...projections].map(b => b.key + ' → ' + formatSecretTarget(b)))]
}

function Usage({ uses }: { uses: string[] }) {
  const list = <ul className="max-h-48 overflow-y-auto" aria-label="この設定での割り当て">{uses.map(use => <li key={use}>{use}</li>)}</ul>
  return <div className="mt-2 break-all text-xs text-gray-600 dark:text-gray-300">
    {uses.length > 5 ? <details><summary className="cursor-pointer">割り当て（{uses.length}件）</summary>{list}</details>
      : uses.length ? list : 'この設定での割り当てなし'}
  </div>
}

export function SecretsSection() {
  const { scopeId, settings } = useSettingsScope()
  const [query, setQuery] = useState('')
  const [secrets, setSecrets] = useState<SettingsSecret[]>([])
  const [isCreateOpen, setIsCreateOpen] = useState(false)
  const [editingSecret, setEditingSecret] = useState<SettingsSecret | null>(null)
  const [keyQuery, setKeyQuery] = useState('')
  const [valueEdits, setValueEdits] = useState<SecretValueEdit[]>([])
  const [name, setName] = useState('')
  const [createTags, setCreateTags] = useState('')
  const [editTags, setEditTags] = useState('')
  const [entries, setEntries] = useState<SecretEntry[]>([emptyEntry()])
  const [error, setError] = useState('')
  const [isSubmitting, setIsSubmitting] = useState(false)

  const reload = useCallback(async () => {
    if (!scopeId) return
    try { setSecrets(await createAgentAPIProxyClientFromStorage().listSettingsSecrets(scopeId)); setError('') }
    catch { setError('シークレットを読み込めませんでした') }
  }, [scopeId])
  useEffect(() => { void reload() }, [reload])

  const resetCreate = () => {
    setIsCreateOpen(false); setName(''); setCreateTags(''); setEntries([emptyEntry()]); setError('')
  }
  const closeCreate = () => { if (!isSubmitting) resetCreate() }

  const openEdit = (secret: SettingsSecret) => {
    setEditingSecret(secret)
    setEditTags(secret.tags?.join(', ') ?? '')
    setKeyQuery('')
    setValueEdits(secret.keys.map(key => ({ key, value: '', existing: true, deleted: false })))
    setError('')
  }
  const closeEdit = () => {
    if (isSubmitting) return
    setEditingSecret(null); setValueEdits([]); setError('')
  }

  const create = async (event: React.FormEvent) => {
    event.preventDefault()
    if (!name.trim()) { setError('名前を入力してください'); return }
    if (entries.some(entry => entry.type === 'unset')) { setError('各項目の用途を選択してください'); return }
    const valid = entries.filter(entry => entryKey(entry) && entry.value)
    if (valid.length !== entries.length) { setError('すべての項目に名前またはパスと値を入力してください'); return }
    if (new Set(valid.map(entryKey)).size !== valid.length) { setError('環境変数名、パス、またはキーが重複しています'); return }
    try {
      setIsSubmitting(true); setError('')
      const tags = parseTags(createTags)
      await createAgentAPIProxyClientFromStorage().createSettingsSecret(scopeId, { ...buildSecretPayload(name, valid), ...(tags.length ? { tags } : {}) })
      resetCreate(); await reload()
    } catch { setError('シークレットを保存できませんでした') }
    finally { setIsSubmitting(false) }
  }

  const saveEdits = async (event: React.FormEvent) => {
    event.preventDefault()
    if (!editingSecret) return
    const active = valueEdits.filter(entry => !entry.deleted)
    if (active.some(entry => !entry.key.trim())) { setError('追加する項目のキーを入力してください'); return }
    if (active.some(entry => !entry.existing && !entry.value)) { setError('追加する項目の値を入力してください'); return }
    const keys = active.map(entry => entry.key.trim())
    if (new Set(keys).size !== keys.length) { setError('キーが重複しています'); return }
    const values = buildSecretValuePatch(valueEdits)
    const tags = parseTags(editTags)
    const tagsChanged = tags.join(',') !== (editingSecret.tags ?? []).join(',')
    if (Object.keys(values).length === 0 && !tagsChanged) { setError('変更する値、追加する項目、または削除する項目を指定してください'); return }
    if (active.length === 0) { setError('少なくとも1つの項目を残してください'); return }
    try {
      setIsSubmitting(true); setError('')
      await createAgentAPIProxyClientFromStorage().patchSettingsSecretValues(scopeId, editingSecret.id, values, editingSecret.version, tagsChanged ? tags : undefined)
      setEditingSecret(null); setValueEdits([]); await reload()
    } catch { setError('シークレットを更新できませんでした。再読み込みしてもう一度お試しください') }
    finally { setIsSubmitting(false) }
  }

  const visibleEdits = valueEdits.map((entry, index) => ({ entry, index }))
    .filter(({ entry }) => !entry.existing || entry.key.toLowerCase().includes(keyQuery.trim().toLowerCase()))
  const search = query.trim().toLowerCase()
  const rows = secrets.map(secret => ({ secret, uses: secretUses(secret, settings.secret_bindings) }))
    .filter(({ secret, uses }) => [secret.name, ...secret.keys, ...(secret.tags ?? []), ...uses]
      .some(text => text.toLowerCase().includes(search)))

  return <>
    <SettingsPageHeader title="シークレット" description="環境変数や MCP の値は通常の保存で自動登録されます。同じキーを使うすべての利用先の値をまとめて更新できます。" />
    <div className="space-y-4">
      <div className="flex items-center justify-between gap-4">
        <p className="text-sm text-gray-600 dark:text-gray-400">再利用するには、利用先で「既存のシークレットを使う」を開きます。ここに表示する割り当ては現在の設定に限られ、プロファイルや SlackBot などの参照は含みません。</p>
        <button type="button" onClick={() => setIsCreateOpen(true)} className="inline-flex shrink-0 items-center gap-1.5 rounded-md bg-blue-600 px-4 py-2 text-sm font-medium text-white transition-colors hover:bg-blue-700"><Plus className="h-4 w-4" /> 追加</button>
      </div>
      {error && !isCreateOpen && !editingSecret && <p role="alert" className="text-sm text-red-600">{error}</p>}
      {!!secrets.length && <input type="search" aria-label="シークレットを検索" placeholder="名前・キー・タグ・割り当て先で検索" value={query} onChange={event => setQuery(event.target.value)} className="w-full rounded-lg border bg-transparent px-3 py-2 text-sm" />}
      {rows.length > 0 ? <div className="space-y-2">{rows.map(({ secret, uses }) => <div key={secret.id} className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-gray-200 p-4 transition-colors hover:border-gray-300 dark:border-gray-700 dark:hover:border-gray-600">
        <div className="flex min-w-0 flex-1 basis-64 items-center gap-3 break-all"><KeyRound className="h-5 w-5 shrink-0 text-gray-400" /><div className="min-w-0"><div className="font-medium text-gray-900 dark:text-white">{secret.name}</div><div className="mt-1 truncate text-xs text-gray-500">キー: {secret.keys.join(', ')}</div>{!!secret.tags?.length && <div className="mt-1 truncate text-xs text-gray-500">タグ: {secret.tags.join(', ')}</div>}<Usage uses={uses} /></div></div>
        <div className="flex items-center gap-1"><button type="button" className="rounded px-3 py-1 text-sm text-blue-600 hover:bg-blue-50 dark:text-blue-400 dark:hover:bg-blue-900/20" onClick={() => openEdit(secret)}>キーと値を編集</button><button type="button" className="rounded px-3 py-1 text-sm text-red-600 hover:bg-red-50 dark:text-red-400 dark:hover:bg-red-900/20" onClick={async () => { if (confirm(`「${secret.name}」を削除しますか？`)) { await createAgentAPIProxyClientFromStorage().deleteSettingsSecret(scopeId, secret.id); await reload() } }}>削除</button></div>
      </div>)}</div> : !error && <div className="rounded-lg bg-gray-50 py-8 text-center text-sm text-gray-500 dark:bg-gray-800 dark:text-gray-400">{secrets.length ? '条件に合うシークレットがありません' : 'シークレットはまだありません'}</div>}
    </div>

    {isCreateOpen && <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
      <div className="w-full max-w-2xl overflow-hidden rounded-lg bg-white shadow-xl dark:bg-gray-800">
        <div className="flex items-center justify-between border-b border-gray-200 px-6 py-4 dark:border-gray-700"><h2 className="text-lg font-semibold text-gray-900 dark:text-white">シークレットを追加</h2><button type="button" aria-label="閉じる" disabled={isSubmitting} onClick={closeCreate} className="text-gray-400 hover:text-gray-600 disabled:opacity-50 dark:hover:text-gray-300"><X className="h-5 w-5" /></button></div>
        <form onSubmit={create} className="max-h-[75vh] space-y-5 overflow-y-auto px-6 py-4">
          {error && <div role="alert" className="rounded-md border border-red-200 bg-red-50 p-3 text-sm text-red-700 dark:border-red-800 dark:bg-red-900/20 dark:text-red-400">{error}</div>}
          <label className="block text-sm font-medium text-gray-700 dark:text-gray-300">名前 <span className="text-red-500">*</span><input autoFocus value={name} onChange={e => setName(e.target.value)} placeholder="例: GitHub integration" className="mt-1 w-full rounded-md border border-gray-300 bg-white px-3 py-2 text-sm focus:border-transparent focus:outline-none focus:ring-2 focus:ring-blue-500 dark:border-gray-600 dark:bg-gray-700 dark:text-white" /></label>
          <SecretTagsInput value={createTags} onChange={setCreateTags} />
          <div>
            <div className="mb-2"><div className="text-sm font-medium text-gray-700 dark:text-gray-300">登録する項目 <span className="text-red-500">*</span></div><p className="mt-1 text-xs text-gray-500">最初に用途を選んでください。値や内容は保存後に再表示されません。</p></div>
            <div className="space-y-3">{entries.map((entry, index) => <div key={index} className="rounded-lg border border-gray-200 bg-gray-50 p-3 dark:border-gray-600 dark:bg-gray-900/40">
              <div className="mb-3 flex items-start justify-between gap-2">
                <fieldset className="min-w-0 flex-1"><legend className="mb-2 text-xs font-medium text-gray-600 dark:text-gray-400">用途</legend><div className="grid grid-cols-3 gap-2">{([
                  { type: 'env', label: '環境変数', description: 'Env' },
                  { type: 'file', label: 'ファイル', description: 'File' },
                  { type: 'kv', label: 'その他', description: 'Key / Value' },
                ] as const).map(option => <button key={option.type} type="button" aria-pressed={entry.type === option.type} onClick={() => setEntries(rows => rows.map((row, i) => i === index ? { ...emptyEntry(), type: option.type } : row))} className={`rounded-md border px-2 py-2 text-left transition-colors ${entry.type === option.type ? 'border-blue-500 bg-blue-50 text-blue-700 ring-1 ring-blue-500 dark:bg-blue-900/30 dark:text-blue-300' : 'border-gray-300 bg-white text-gray-700 hover:border-gray-400 dark:border-gray-600 dark:bg-gray-700 dark:text-gray-300'}`}><span className="block text-sm font-medium">{option.label}</span><span className="block text-[10px] text-gray-500 dark:text-gray-400">{option.description}</span></button>)}</div></fieldset>
                <button type="button" aria-label={`項目 ${index + 1} を削除`} onClick={() => setEntries(rows => rows.length === 1 ? [emptyEntry()] : rows.filter((_, i) => i !== index))} className="mt-1 p-1 text-gray-400 hover:text-red-500"><X className="h-4 w-4" /></button>
              </div>
              {entry.type === 'unset' && <p className="text-center text-xs text-gray-500">用途を選ぶと入力欄が表示されます</p>}
              {entry.type === 'env' && <div className="grid gap-2 sm:grid-cols-2"><input aria-label={`環境変数名 ${index + 1}`} className="rounded-md border border-gray-300 bg-white px-3 py-2 font-mono text-sm dark:border-gray-600 dark:bg-gray-700" placeholder="API_TOKEN" value={entry.target} onChange={e => setEntries(rows => rows.map((row, i) => i === index ? { ...row, target: e.target.value } : row))} /><input aria-label={`環境変数の値 ${index + 1}`} type="password" autoComplete="new-password" className="rounded-md border border-gray-300 bg-white px-3 py-2 font-mono text-sm dark:border-gray-600 dark:bg-gray-700" placeholder="値" value={entry.value} onChange={e => setEntries(rows => rows.map((row, i) => i === index ? { ...row, value: e.target.value } : row))} /></div>}
              {entry.type === 'file' && <div className="space-y-2"><input aria-label={`配置パス ${index + 1}`} className="w-full rounded-md border border-gray-300 bg-white px-3 py-2 font-mono text-sm dark:border-gray-600 dark:bg-gray-700" placeholder=".config/service/credential" value={entry.target} onChange={e => setEntries(rows => rows.map((row, i) => i === index ? { ...row, target: e.target.value } : row))} /><p className="text-xs text-gray-500">相対パスはセッションのホームディレクトリを基準に配置されます。</p><textarea aria-label={`ファイル内容 ${index + 1}`} rows={3} className="w-full rounded-md border border-gray-300 bg-white px-3 py-2 font-mono text-sm dark:border-gray-600 dark:bg-gray-700" placeholder="ファイルの内容" value={entry.value} onChange={e => setEntries(rows => rows.map((row, i) => i === index ? { ...row, value: e.target.value } : row))} /><label className="block text-xs text-gray-500">パーミッション<select aria-label={`パーミッション ${index + 1}`} className="ml-2 w-24 rounded-md border border-gray-300 bg-white px-2 py-1 font-mono text-sm dark:border-gray-600 dark:bg-gray-700" value={entry.permissions} onChange={e => setEntries(rows => rows.map((row, i) => i === index ? { ...row, permissions: e.target.value as SecretEntry['permissions'] } : row))}><option value="0600">0600</option><option value="0400">0400</option></select></label></div>}
              {entry.type === 'kv' && <div className="grid gap-2 sm:grid-cols-2"><input aria-label={`キー ${index + 1}`} className="rounded-md border border-gray-300 bg-white px-3 py-2 font-mono text-sm dark:border-gray-600 dark:bg-gray-700" placeholder="キー" value={entry.key} onChange={e => setEntries(rows => rows.map((row, i) => i === index ? { ...row, key: e.target.value } : row))} /><input aria-label={`値 ${index + 1}`} type="password" autoComplete="new-password" className="rounded-md border border-gray-300 bg-white px-3 py-2 font-mono text-sm dark:border-gray-600 dark:bg-gray-700" placeholder="値" value={entry.value} onChange={e => setEntries(rows => rows.map((row, i) => i === index ? { ...row, value: e.target.value } : row))} /></div>}
            </div>)}</div>
            <button type="button" className="mt-3 inline-flex items-center gap-1 text-sm text-blue-600 hover:text-blue-800 dark:text-blue-400" onClick={() => setEntries(rows => [...rows, emptyEntry()])}><Plus className="h-4 w-4" /> 項目を追加</button>
          </div>
          <div className="flex justify-end gap-3 border-t border-gray-200 pt-4 dark:border-gray-700"><button type="button" disabled={isSubmitting} onClick={closeCreate} className="rounded-md bg-gray-100 px-4 py-2 text-sm text-gray-700 hover:bg-gray-200 disabled:opacity-50 dark:bg-gray-700 dark:text-gray-300 dark:hover:bg-gray-600">キャンセル</button><button type="submit" disabled={isSubmitting} className="rounded-md bg-blue-600 px-4 py-2 text-sm font-medium text-white hover:bg-blue-700 disabled:opacity-50">{isSubmitting ? '保存中…' : '保存'}</button></div>
        </form>
      </div>
    </div>}

    {editingSecret && <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
      <div className="w-full max-w-2xl overflow-hidden rounded-lg bg-white shadow-xl dark:bg-gray-800">
        <div className="flex items-center justify-between border-b border-gray-200 px-6 py-4 dark:border-gray-700"><div><h2 className="text-lg font-semibold text-gray-900 dark:text-white">{editingSecret.name} のキーと値を編集</h2><p className="mt-1 text-xs text-gray-500">保存済みの値は表示されません。空欄のままなら現在の値を保持します。</p></div><button type="button" aria-label="閉じる" disabled={isSubmitting} onClick={closeEdit} className="text-gray-400 hover:text-gray-600 disabled:opacity-50 dark:hover:text-gray-300"><X className="h-5 w-5" /></button></div>
        <form onSubmit={saveEdits} className="max-h-[75vh] space-y-4 overflow-y-auto px-6 py-4">
          {error && <div role="alert" className="rounded-md border border-red-200 bg-red-50 p-3 text-sm text-red-700 dark:border-red-800 dark:bg-red-900/20 dark:text-red-400">{error}</div>}
          <div className="rounded-lg border p-3 text-sm">
            値を変更すると、同じキーを参照するプロファイルなどにも反映されます。
            <Usage uses={secretUses(editingSecret, settings.secret_bindings)} />
          </div>
          <SecretTagsInput value={editTags} onChange={setEditTags} />
          <details open={editingSecret.keys.length <= 5}>
            <summary className="cursor-pointer text-sm">キーと値（{valueEdits.length}件）</summary>
            <input type="search" aria-label="キー名で検索" placeholder="キー名で検索" value={keyQuery}
              onChange={event => setKeyQuery(event.target.value)} onKeyDown={event => { if (event.key === 'Enter') event.preventDefault() }}
              className="my-2 w-full rounded-lg border bg-transparent px-3 py-2 text-sm" />
            {!visibleEdits.length && <p role="status">一致するキーがありません。</p>}
          <div className="max-h-[40vh] space-y-3 overflow-y-auto">{visibleEdits.map(({ entry, index }) => <div key={`${entry.existing ? 'existing' : 'new'}-${index}`} className={`grid gap-2 rounded-lg border p-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto] ${entry.deleted ? 'border-red-200 bg-red-50/50 opacity-70 dark:border-red-900 dark:bg-red-900/10' : 'border-gray-200 bg-gray-50 dark:border-gray-600 dark:bg-gray-900/40'}`}>
            <input aria-label={`キー ${index + 1}`} readOnly={entry.existing} className="rounded-md border border-gray-300 bg-white px-3 py-2 font-mono text-sm read-only:bg-gray-100 dark:border-gray-600 dark:bg-gray-700 dark:read-only:bg-gray-800" placeholder="キー" value={entry.key} onChange={e => setValueEdits(rows => rows.map((row, i) => i === index ? { ...row, key: e.target.value } : row))} />
            <input aria-label={`新しい値 ${index + 1}`} disabled={entry.deleted} type="password" autoComplete="new-password" className="rounded-md border border-gray-300 bg-white px-3 py-2 font-mono text-sm disabled:opacity-50 dark:border-gray-600 dark:bg-gray-700" placeholder={entry.existing ? '変更する場合のみ入力' : '値'} value={entry.value} onChange={e => setValueEdits(rows => rows.map((row, i) => i === index ? { ...row, value: e.target.value } : row))} />
            <button type="button" className={`rounded px-3 py-2 text-sm ${entry.deleted ? 'text-blue-600 hover:bg-blue-50 dark:text-blue-400' : 'text-red-600 hover:bg-red-50 dark:text-red-400'}`} onClick={() => setValueEdits(rows => entry.existing ? rows.map((row, i) => i === index ? { ...row, deleted: !row.deleted, value: '' } : row) : rows.filter((_, i) => i !== index))}>{entry.deleted ? '元に戻す' : '削除'}</button>
          </div>)}</div>
          <button type="button" className="inline-flex items-center gap-1 text-sm text-blue-600 hover:text-blue-800 dark:text-blue-400" onClick={() => setValueEdits(rows => [...rows, emptyValueEdit()])}><Plus className="h-4 w-4" /> 項目を追加</button>
          </details>
          <div className="flex justify-end gap-3 border-t border-gray-200 pt-4 dark:border-gray-700"><button type="button" disabled={isSubmitting} onClick={closeEdit} className="rounded-md bg-gray-100 px-4 py-2 text-sm text-gray-700 hover:bg-gray-200 disabled:opacity-50 dark:bg-gray-700 dark:text-gray-300 dark:hover:bg-gray-600">キャンセル</button><button type="submit" disabled={isSubmitting} className="rounded-md bg-blue-600 px-4 py-2 text-sm font-medium text-white hover:bg-blue-700 disabled:opacity-50">{isSubmitting ? '更新中…' : '変更を保存'}</button></div>
        </form>
      </div>
    </div>}
  </>
}

function SecretTagsInput({ value, onChange }: { value: string; onChange: (value: string) => void }) {
  return <label className="block text-sm font-medium text-gray-700 dark:text-gray-300">
    タグ
    <input value={value} onChange={e => onChange(e.target.value)} placeholder="compatible-api-settings" className="mt-1 w-full rounded-md border border-gray-300 bg-white px-3 py-2 text-sm dark:border-gray-600 dark:bg-gray-700 dark:text-white" />
    <span className="mt-1 block text-xs font-normal text-gray-500">複数のタグはカンマで区切ります。互換 API 設定で使う場合は compatible-api-settings を追加します。</span>
  </label>
}
