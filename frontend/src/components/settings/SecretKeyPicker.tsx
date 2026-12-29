'use client'

import { useEffect, useState } from 'react'
import type { SecretBinding, SecretKeyRef, SettingsSecret } from '@/types/settings'
import { createAgentAPIProxyClientFromStorage } from '@/lib/agentapi-proxy-client'

export function SecretKeyPicker({ scope, value, onChange, secrets }: {
  scope?: string
  value?: SecretKeyRef
  onChange: (ref?: SecretKeyRef) => void
  secrets?: SettingsSecret[]
}) {
  const [options, setOptions] = useState<SettingsSecret[]>([])
  const [failed, setFailed] = useState(false)
  const [creating, setCreating] = useState(false)
  const [saving, setSaving] = useState(false)
  const [name, setName] = useState('')
  const [key, setKey] = useState('')
  const [input, setInput] = useState('')
  const [created, setCreated] = useState<SettingsSecret[]>([])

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
  useEffect(() => {
    if (!scope || secrets) return
    let active = true
    setOptions([])
    setFailed(false)
    createAgentAPIProxyClientFromStorage().listSettingsSecrets(scope)
      .then(items => { if (active) setOptions(items) })
      .catch(() => { if (active) setFailed(true) })
    return () => { active = false }
  }, [scope, secrets])
  const choices = [...(secrets ?? options), ...created].flatMap(secret => secret.keys.map(key => ({
    ref: { secret_id: secret.id, key }, label: secret.name + ' / ' + key,
  })))
  const selected = choices.findIndex(({ ref }) => ref.secret_id === value?.secret_id && ref.key === value?.key)
  return <div className="space-y-2 text-sm"><label className="block">
    シークレットとキー
    <select className="block w-full rounded border bg-transparent p-2" value={selected}
      onChange={event => onChange(choices[Number(event.target.value)]?.ref)}>
      <option value={-1}>{value && selected < 0 ? '保存済みの参照' : '選択してください'}</option>
      {choices.map(({ label }, index) => <option key={index} value={index}>{label}</option>)}
    </select>
    </label>
    <button type="button" className="underline" disabled={saving} onClick={() => { setCreating(!creating); setInput('') }}>
      {creating ? '作成を取り消す' : 'シークレットを新規作成'}
    </button>
    {creating && <div className="grid gap-2">
      <input className="rounded border bg-transparent p-2" aria-label="シークレット名" placeholder="シークレット名" value={name} onChange={e => setName(e.target.value)} />
      <input className="rounded border bg-transparent p-2" aria-label="キー名" placeholder="キー名" value={key} onChange={e => setKey(e.target.value)} />
      <input className="rounded border bg-transparent p-2" aria-label="新しい秘密値" type="password" autoComplete="new-password" placeholder="値" value={input} onChange={e => setInput(e.target.value)} />
      <button type="button" className="rounded border p-2" disabled={saving || !input || !name.trim() || !key.trim()} onClick={create}>今すぐ作成して選択</button>
    </div>}
    {failed && <span role="alert">シークレットの取得または作成に失敗しました</span>}
  </div>
}

export function SecretBindingEditor({ scope, secrets, servers, bindings, onChange, profile, credentials, saved = [] }: {
  scope?: string
  secrets?: SettingsSecret[]
  servers?: string[]
  bindings: SecretBinding[]
  onChange: (next: SecretBinding[]) => void
  profile?: boolean
  credentials?: boolean
  saved?: SecretBinding[]
}) {
  const [name, setName] = useState('')
  const [server, setServer] = useState('')
  const [kind, setKind] = useState(credentials ? 'credential' : servers && !profile ? 'mcp_env' : 'env')
  const [source, setSource] = useState<SecretKeyRef>()
  const mcp = kind.startsWith('mcp_')
  const labels: Record<string, string> = { env: '環境変数', mcp_env: 'MCP 環境変数', mcp_header: 'MCP ヘッダー', file: 'ファイル', credential: '認証情報' }
  const sameTarget = (a: SecretBinding, b: SecretBinding) => a.kind === b.kind && a.name === b.name && a.server === b.server
  const combined = [...saved.filter(b => !bindings.some(next => sameTarget(b, next))), ...bindings]
  const visible = combined.filter(b => profile || (credentials ? b.kind === 'credential' : servers ? b.kind.startsWith('mcp_') : b.kind === 'env'))
  return <fieldset className="mt-4 space-y-3 rounded border p-4">
    <legend>既存のシークレットを割り当てる</legend>
    {visible.map(b => <div key={JSON.stringify([b.kind,b.server,b.name])} className="break-all text-sm">
      {labels[b.kind]} {b.server} {b.name} ← {secrets?.find(item => item.id === b.secret_id)?.name ?? b.secret_id} / {b.key}
      {bindings.includes(b) && <button type="button" className="ml-2 underline" onClick={() => onChange(bindings.filter(item => item !== b))}>取り消す</button>}
    </div>)}
    <select aria-label="割り当て先" className="rounded border bg-transparent p-2" value={kind} onChange={e => setKind(e.target.value)}>
      {Object.entries(labels).filter(([type]) => profile ? type !== 'credential' : (credentials ? type === 'credential' : servers ? type.startsWith('mcp_') : type === 'env')).map(([type,label]) => <option key={type} value={type}>{label}</option>)}
    </select>
    {mcp && <select aria-label="MCP サーバー" className="rounded border bg-transparent p-2" value={server} onChange={e => setServer(e.target.value)}>
      <option value="">サーバーを選択</option>
      {servers?.map(id => <option key={id}>{id}</option>)}
    </select>}
    {credentials ? <select aria-label="認証情報の種類" value={name} className="block w-full rounded border bg-transparent p-2" onChange={e => setName(e.target.value)}>
      <option value="">認証情報を選択</option>
      <option value="claude_oauth">Claude OAuth トークン</option>
      <option value="aws_access_key_id">AWS アクセスキー ID</option>
      <option value="aws_secret_access_key">AWS シークレットアクセスキー</option>
      <option value="codex_api_key">Codex API キー</option>
      <option value="claude_api_key">Claude API キー</option>
    </select> : <input className="block w-full rounded border bg-transparent p-2" aria-label="割り当て先の名前" placeholder={kind === 'file' ? '登録済みファイルの絶対パス' : kind === 'mcp_header' ? 'Authorization' : 'API_TOKEN'} value={name} onChange={e => setName(e.target.value)} />}
    <SecretKeyPicker scope={scope} secrets={secrets} value={source} onChange={setSource} />
    <button type="button" className="rounded border px-3 py-2 disabled:opacity-50" disabled={!source || !name.trim() || (mcp && !servers?.includes(server))} onClick={() => {
      if (!source) return
      const next = { ...source, kind, name: name.trim(), server: mcp ? server : undefined }
      onChange([...bindings.filter(b => b.kind !== kind || b.server !== next.server || b.name !== next.name), next])
      setSource(undefined)
      setName('')
    }}>割り当てを追加</button>
  </fieldset>
}
