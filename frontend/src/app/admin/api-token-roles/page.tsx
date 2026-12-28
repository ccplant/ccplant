'use client'

import { useCallback, useEffect, useMemo, useState, type FormEvent } from 'react'
import { Alert, EmptyState, PageIntro, ResourceList, ResourceRow, Tag, actionClass } from '@/design-system'
import { createCurrentDeploymentAgentAPIProxyClient } from '@/lib/agentapi-proxy-client'
import type { AdminApiTokenRoleCatalog, CustomApiTokenRole } from '@/types/api_token'

function GrantPicker({ title, options, picked, onChange }: {
  title: string
  options: { id: string; label: string }[]
  picked: string[]
  onChange: (next: string[]) => void
}) {
  const [search, setSearch] = useState('')
  const query = search.toLowerCase().trim()
  const available = new Set(options.map(({ id }) => id))
  const previousOptions = picked.filter((id) => !available.has(id)).map((id) => ({ id, label: id }))
  const visible = [...options, ...previousOptions].filter(({ id, label }) => id.includes(query) || label.toLowerCase().includes(query))
  return (
    <fieldset className="space-y-2">
      <legend className="font-medium">{title}（{picked.length} 件）</legend>
      <input
        type="search"
        aria-label={`${title}を検索`}
        className="block w-full rounded-md border border-gray-300 dark:border-gray-600 bg-transparent px-3 py-2 text-sm"
        value={search}
        onChange={(event) => setSearch(event.currentTarget.value)}
        placeholder={`${title}を検索`}
      />
      <div className="max-h-48 overflow-auto space-y-1">
        {visible.map(({ id, label }) => (
          <label key={id} className="flex items-center gap-2 text-sm">
            <input
              type="checkbox"
              checked={picked.includes(id)}
              onChange={(event) => onChange(event.currentTarget.checked ? [...picked, id] : picked.filter((value) => value !== id))}
            />
            <span>{label}</span>
          </label>
        ))}
        {visible.length === 0 && <p className="text-sm">該当する項目がありません。</p>}
      </div>
    </fieldset>
  )
}

const newRole = (): CustomApiTokenRole => ({ id: '', label: '', permissions: [], roles: [] })

export default function AdminApiTokenRolesPage() {
  const client = useMemo(() => createCurrentDeploymentAgentAPIProxyClient(), [])
  const [catalog, setCatalog] = useState<AdminApiTokenRoleCatalog | null>(null)
  const [draft, setDraft] = useState<CustomApiTokenRole | null>(null)
  const [editing, setEditing] = useState(false)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const [status, setStatus] = useState('')

  const reload = useCallback(async () => {
    setLoading(true)
    setError('')
    try {
      setCatalog(await client.getAdminApiTokenRoleCatalog())
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : 'ロールを読み込めませんでした。')
    } finally {
      setLoading(false)
    }
  }, [client])

  useEffect(() => { void reload() }, [reload])

  async function persist(roles: CustomApiTokenRole[], message: string) {
    if (!catalog || saving || loading) return
    setSaving(true)
    setError('')
    setStatus('')
    try {
      const saved = await client.saveAdminApiTokenRoleCatalog({ revision: catalog.revision, roles })
      setCatalog({ ...catalog, ...saved })
      setDraft(null)
      setStatus(message)
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : 'ロールを保存できませんでした。')
    } finally {
      setSaving(false)
    }
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!draft || !catalog) return
    const role = { ...draft, id: draft.id.trim(), label: draft.label.trim() }
    if (!editing && [...catalog.roles, ...catalog.built_in_roles].some(({ id }) => id === role.id)) {
      setError('このロール ID は使用されています。')
      return
    }
    const roles = editing ? catalog.roles.map((item) => item.id === role.id ? role : item) : [...catalog.roles, role]
    void persist(roles, 'ロールを保存しました。')
  }

  const busy = saving || loading
  return (
    <div className="cc-page">
      <div className="cc-page__content space-y-4">
        <PageIntro title="ロール" description="個別権限と既存ロールを組み合わせて、トークン発行やセッションプロファイルで使うロールを定義します。">
          <button type="button" className={actionClass()} disabled={busy || draft !== null} onClick={() => void reload()}>再読み込み</button>
          <button type="button" className={actionClass('primary')} disabled={!catalog || busy || draft !== null} onClick={() => {
            setEditing(false)
            setDraft(newRole())
          }}>ロールを作成</button>
        </PageIntro>
        {error && <Alert tone="danger">{error}</Alert>}
        {loading && <p role="status">ロールを読み込み中…</p>}
        {status && <p role="status">{status}</p>}
        {catalog && draft && (
          <form className="space-y-3" onSubmit={submit}>
            <fieldset disabled={busy} className="space-y-3">
              <legend className="font-semibold">{editing ? 'ロールを編集' : 'ロールを作成'}</legend>
              <label className="block">
                ロール ID
                <input className="block w-full rounded-md border border-gray-300 dark:border-gray-600 bg-transparent px-3 py-2 text-sm" required maxLength={64} pattern="[a-z][a-z0-9]*(?:-[a-z0-9]+)*"
                  disabled={editing} value={draft.id} onChange={(event) => setDraft({ ...draft, id: event.currentTarget.value })} />
              </label>
              <label className="block">
                表示名
                <input className="block w-full rounded-md border border-gray-300 dark:border-gray-600 bg-transparent px-3 py-2 text-sm" required maxLength={64} value={draft.label}
                  onChange={(event) => setDraft({ ...draft, label: event.currentTarget.value })} />
              </label>
              <GrantPicker title="含めるロール"
                options={[...catalog.built_in_roles, ...catalog.roles.filter(({ id }) => id !== draft.id)]
                  .map(({ id, label }) => ({ id, label: `${label} (${id})` }))}
                picked={draft.roles} onChange={(roles) => setDraft({ ...draft, roles })} />
              <GrantPicker title="個別権限" options={catalog.permissions.map((id) => ({ id, label: id }))}
                picked={draft.permissions} onChange={(permissions) => setDraft({ ...draft, permissions })} />
              <div className="flex gap-2">
                <button type="submit" className={actionClass('primary')} disabled={draft.permissions.length + draft.roles.length === 0}>保存</button>
                <button type="button" className={actionClass()} onClick={() => setDraft(null)}>キャンセル</button>
              </div>
            </fieldset>
          </form>
        )}
        {catalog && (
          <ResourceList aria-label="独自ロール">
            {catalog.roles.length === 0 && !draft && <EmptyState title="独自ロールはありません" />}
            {catalog.roles.map((role) => (
              <ResourceRow key={role.id} actions={
                <>
                  <button type="button" className={actionClass()} disabled={busy || draft !== null} onClick={() => {
                    setEditing(true)
                    setDraft(role)
                  }}>編集</button>
                  <button type="button" className={actionClass('quiet')} disabled={busy || draft !== null} onClick={() => {
                    if (window.confirm(`ロール「${role.label}」を削除しますか？`)) {
                      void persist(catalog.roles.filter(({ id }) => id !== role.id), 'ロールを削除しました。')
                    }
                  }}>削除</button>
                </>
              }>
                <h2 className="font-semibold">{role.label}</h2>
                <code>{role.id}</code>
                <div className="flex flex-wrap gap-1">
                  {role.roles.map((id) => <Tag key={id}>{id}</Tag>)}
                  {role.permissions.map((permission) => <Tag key={permission}>{permission}</Tag>)}
                </div>
              </ResourceRow>
            ))}
          </ResourceList>
        )}
      </div>
    </div>
  )
}
