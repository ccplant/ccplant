'use client'

import { useEffect, useState } from 'react'
import { actionClass } from '@/design-system'
import { credentialNames, formatSecretTarget, targetLabels as labels } from './secretTargets'
import type { SecretBinding, SecretKeyRef, SettingsSecret } from '@/types/settings'
import { createAgentAPIProxyClientFromStorage } from '@/lib/agentapi-proxy-client'

function useCatalog(scope?: string, secrets?: SettingsSecret[]) {
  const [options, setOptions] = useState<SettingsSecret[]>()
  const [failed, setFailed] = useState(false)
  const [created, setCreated] = useState<SettingsSecret[]>([])
  useEffect(() => {
    if (!scope || secrets) return
    let active = true
    setOptions(undefined)
    setFailed(false)
    createAgentAPIProxyClientFromStorage().listSettingsSecrets(scope)
      .then(items => { if (active) setOptions(items) })
      .catch(() => { if (active) setFailed(true) })
    return () => { active = false }
  }, [scope, secrets])

  return { loading: scope && !secrets && !options && !failed, items: [...(secrets ?? options ?? []), ...created], failed, setFailed, setCreated }
}

type PickerProps = {
  scope?: string
  value?: SecretKeyRef
  onChange: (ref?: SecretKeyRef) => void
  secrets?: SettingsSecret[]
}

export function SecretKeyPicker(props: PickerProps) {
  const catalog = useCatalog(props.scope, props.secrets)
  return <Picker {...props} catalog={catalog} />
}

function Picker({ scope, value, onChange, catalog, existingOnly }: PickerProps & { existingOnly?: boolean; catalog: ReturnType<typeof useCatalog> }) {
  const { items, failed, setFailed, setCreated } = catalog
  const [query, setQuery] = useState('')
  const [creating, setCreating] = useState(false)
  const [saving, setSaving] = useState(false)
  const [name, setName] = useState('')
  const [key, setKey] = useState('')
  const [input, setInput] = useState('')
  const create = async () => {
    if (saving || !key.trim() || !name.trim() || !input) return
    setSaving(true)
    setFailed(false)
    try {
      const client = createAgentAPIProxyClientFromStorage()
      const owner = scope || (await client.getUserInfo()).principal_id
      if (!owner) throw new Error('missing settings scope')
      const item = await client.createSettingsSecret(owner, { name: name.trim(), values: { [key.trim()]: input } })
      setCreated(previous => [...previous, item])
      onChange({ secret_id: item.id, key: key.trim() })
      setCreating(false)
      setInput('')
      setKey('')
      setName('')
    } catch {
      setFailed(true)
    } finally {
      setSaving(false)
    }
  }
  const choices = items.flatMap(secret => secret.keys.map(key => ({
    ref: { secret_id: secret.id, key }, label: secret.name + ' / ' + key,
  })))
  const selected = choices.findIndex(({ ref }) => ref.secret_id === value?.secret_id && ref.key === value?.key)
  return <div className="space-y-2 text-sm">
    {choices.length > 5 && <input type="search" aria-label="キー名で検索" placeholder="キー名で検索"
      className="w-full rounded border bg-transparent p-2" value={query} onChange={event => setQuery(event.target.value)}
      onKeyDown={event => { if (event.key === 'Enter') event.preventDefault() }} />}
    <label className="block">
    シークレットとキー
    <select className="block w-full rounded border bg-transparent p-2" value={selected}
      onChange={event => onChange(choices[Number(event.target.value)]?.ref)}>
      <option value={-1}>{value && selected < 0 ? '保存済みの参照' : '選択してください'}</option>
      {choices.map(({ label, ref }, index) =>
        (index === selected || ref.key.toLowerCase().includes(query.trim().toLowerCase()))
          && <option key={index} value={index}>{label}</option>)}
    </select>
    </label>
    {!existingOnly && <button type="button" className="underline" disabled={saving} onClick={() => { setCreating(!creating); setInput('') }}>
      {creating ? '作成を取り消す' : 'シークレットを新規作成'}
    </button>}
    {creating && <div className="grid gap-2">
      <input className="rounded border bg-transparent p-2" aria-label="シークレット名" placeholder="シークレット名" value={name} onChange={e => setName(e.target.value)} />
      <input className="rounded border bg-transparent p-2" aria-label="キー名" placeholder="キー名" value={key} onChange={e => setKey(e.target.value)} />
      <input className="rounded border bg-transparent p-2" aria-label="新しい秘密値" type="password" autoComplete="new-password" placeholder="値" value={input} onChange={e => setInput(e.target.value)} />
      <button type="button" className="rounded border p-2" disabled={saving || !input || !name.trim() || !key.trim()} onClick={create}>今すぐ作成して選択</button>
    </div>}
    {failed && <span role="alert">シークレットの取得または作成に失敗しました</span>}
  </div>
}

export function SecretBindingEditor({ scope, secrets, servers, bindings, onChange, profile, files = [], credentials, saved = [] }: {
  scope?: string
  secrets?: SettingsSecret[]
  servers?: string[]
  bindings: SecretBinding[]
  onChange: (next: SecretBinding[]) => void
  profile?: boolean
  files?: string[]
  credentials?: boolean
  saved?: SecretBinding[]
}) {
  const [name, setName] = useState('')
  const [server, setServer] = useState('')
  const [kind, setKind] = useState(credentials ? 'credential' : servers && !profile ? 'mcp_env' : 'env')
  const [source, setSource] = useState<SecretKeyRef>()
  const mcp = kind.startsWith('mcp_')
  const sameTarget = (a: SecretBinding, b: SecretBinding) => a.kind === b.kind && a.name === b.name && a.server === b.server
  const combined = [...saved.filter(b => !bindings.some(next => sameTarget(b, next))), ...bindings]
  const visible = combined.filter(b => profile || (credentials ? b.kind === 'credential' : servers ? b.kind.startsWith('mcp_') : b.kind === 'env'))
  const [expanded, setExpanded] = useState(false)
  const catalog = useCatalog(expanded ? scope : undefined, secrets)
  const kinds = Object.keys(labels).filter(type => profile ? type !== 'credential' : servers && !credentials ? type.startsWith('mcp_') : type === kind)
  const from = (ref: SecretKeyRef) => (catalog.items.find(item => item.id === ref.secret_id)?.name ?? ref.secret_id) + ' / ' + ref.key
  const next = source && { ...source, kind, name: name.trim(), server: mcp ? server : undefined }
  const ready = next && next.name && (!mcp || servers?.includes(server)) && (kind !== 'file' || files.includes(name))
  const previous = next && visible.find(b => sameTarget(b, next))
  const unchanged = previous && previous.secret_id === source?.secret_id && previous.key === source?.key
  const header = kind === 'mcp_header'
  const field = 'mt-1 block w-full rounded-lg border bg-white p-2.5 dark:bg-gray-800'

  const pendingCount = visible.filter(b => bindings.includes(b)).length

  return <div className="mt-4 min-w-0 space-y-3 text-sm">
    <button type="button" className={actionClass('quiet')} aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
      <span aria-hidden="true">{expanded ? '▾' : '▸'}</span>
      既存のシークレットを使う
    </button>
    {pendingCount > 0 && <p role="status">未保存の割り当てが {pendingCount} 件あります。{profile ? 'プロファイル' : '設定'}を保存すると反映されます。</p>}
    {expanded && <fieldset className="min-w-0 space-y-4 rounded-xl border p-4">
      <legend className="px-1 font-semibold">既存のキーを再利用</legend>
      {visible.length > 0 && <ul className="divide-y dark:divide-gray-700">
        {visible.map(b => {
          const pending = bindings.includes(b)
          return <li key={JSON.stringify([b.kind, b.server, b.name])} className="flex flex-wrap items-center gap-2 py-2">
            <div className="min-w-0 flex-1 basis-48 break-all">{from(b)} → <strong>{formatSecretTarget(b)}</strong></div>
            <span className={pending ? 'text-amber-800 dark:text-amber-300' : ''}>{pending ? '未保存' : '保存済み'}</span>
            {pending && <button type="button" className={actionClass('quiet')} onClick={() => onChange(bindings.filter(item => item !== b))}>取り消す</button>}
          </li>
        })}
      </ul>}
      {!catalog.items.some(item => item.keys.length) ? <p>{catalog.loading ? '読み込み中…' : catalog.failed ? 'シークレットを取得できませんでした。' : '選択できるキーがありません。設定の「シークレット」でキーを追加できます。'}</p> : <>
      <div className="space-y-2">
        <h4 className="font-semibold">1. 使用するキーを選ぶ</h4>
        <Picker existingOnly scope={scope} catalog={catalog} value={source} onChange={setSource} />
      </div>
      <div className="space-y-3">
        <h4 className="font-semibold">2. 割り当て先を指定する</h4>
        {kinds.length > 1 && <div role="group" aria-label="割り当て先" className="flex flex-wrap gap-2">
          {kinds.map(type => <button key={type} type="button" aria-pressed={kind === type}
            className={actionClass(kind === type ? 'primary' : 'secondary')}
            onClick={() => {
              if (kind === type) return
              setKind(type)
              setName('')
              if (!type.startsWith('mcp_')) setServer('')
            }}>{labels[type]}</button>)}
        </div>}
        {mcp && (servers?.length ? <label className="block">MCP サーバー
          <select className={field} value={server} onChange={e => setServer(e.target.value)}>
            <option value="">サーバーを選択</option>
            {servers.map(id => <option key={id}>{id}</option>)}
          </select>
        </label> : <p>先に MCP サーバーを登録してください。</p>)}
        {credentials ? <label className="block">認証情報の種類
          <select className={field} value={name} onChange={e => setName(e.target.value)}>
            <option value="">認証情報を選択</option>
            {Object.entries(credentialNames).map(([id, label]) => <option key={id} value={id}>{label}</option>)}
          </select>
        </label> : kind === 'file' ? (files.length ? <label className="block">セッションファイル
          <select className={field} value={name} onChange={e => setName(e.target.value)}>
            <option value="">ファイルを選択</option>
            {files.map(path => <option key={path}>{path}</option>)}
          </select>
        </label> : <p>先に「セッションファイル」でファイルを追加してください。</p>) :
          (!mcp || !!servers?.length) && <label className="block">{header ? 'ヘッダー名' : '環境変数名'}
            <input className={field} placeholder={header ? '例：Authorization' : '例：API_TOKEN'}
              value={name} onChange={e => setName(e.target.value)} />
          </label>}
      </div>
      <div className="space-y-2 rounded-lg bg-gray-50 p-3 dark:bg-gray-800">
        <div aria-live="polite" className="break-all">
          {ready && next ? <p>{from(next)} → <strong>{formatSecretTarget(next)}</strong></p> : 'キーと割り当て先を指定すると、ここで確認できます。'}
          {ready && previous && <p>{unchanged ? '同じ割り当てがすでにあります。' : from(previous) + ' から変更します。'}</p>}
        </div>
        <button type="button" className={actionClass('secondary')} disabled={!ready || !!unchanged} onClick={() => {
          if (!ready || !next) return
          onChange([...bindings.filter(b => !sameTarget(b, next)), next])
          setSource(undefined)
          setName('')
        }}>{previous ? '割り当てを変更' : '割り当てを追加'}</button>
        <p className="text-xs">{profile ? 'プロファイル' : '設定'}を保存すると、割り当てが反映されます。</p>
      </div>
      </>}
    </fieldset>}
  </div>
}
