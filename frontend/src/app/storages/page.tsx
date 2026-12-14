'use client'

import { useEffect, useRef, useState } from 'react'
import { Database, LoaderCircle, Plus, Pencil, Trash2, X } from 'lucide-react'
import TopBar from '../components/TopBar'
import NavigationTabs from '../components/NavigationTabs'
import { useTeamScope } from '../../contexts/TeamScopeContext'
import { createAgentAPIProxyClientFromStorage } from '../../lib/agentapi-proxy-client'
import type { Storage } from '../../types/storage'
import { Alert, EmptyState, PageIntro, ResourceList, ResourceRow, StatusPill, actionClass, type StatusTone } from '@/design-system'

const field = 'w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg bg-white dark:bg-gray-700 text-gray-900 dark:text-white'

function storageState(state: string): { label: string; tone: StatusTone; progress?: boolean } {
  if (state === 'ready' || state === 'active') return { label: '利用可能', tone: 'success' }
  if (state === 'creating' || state === 'syncing' || state === 'deleting') return { label: state === 'deleting' ? '削除中' : '同期中', tone: 'info', progress: true }
  if (state === 'failed' || state === 'error') return { label: 'エラー', tone: 'danger' }
  return { label: state, tone: 'neutral' }
}

export default function StoragesPage() {
  const { getScopeParams } = useTeamScope()
  const [storages, setStorages] = useState<Storage[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [refresh, setRefresh] = useState(0)
  const [editing, setEditing] = useState<Storage | null | undefined>(undefined)
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [saving, setSaving] = useState(false)
  const [formError, setFormError] = useState('')
  const [deleting, setDeleting] = useState<string | null>(null)
  const dialogRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    let current = true
    setLoading(true)
    setError('')
    setEditing(undefined)
    createAgentAPIProxyClientFromStorage().getStorages(getScopeParams())
      .then(result => { if (current) setStorages(result.storages) })
      .catch(err => { if (current) setError(err instanceof Error ? err.message : 'Storage の取得に失敗しました') })
      .finally(() => { if (current) setLoading(false) })
    return () => { current = false }
  }, [getScopeParams, refresh])

  useEffect(() => {
    if (editing === undefined) return
    const previousFocus = document.activeElement as HTMLElement | null
    const escape = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !saving) setEditing(undefined)
      if (event.key === 'Tab') {
        const controls = dialogRef.current?.querySelectorAll<HTMLElement>('button:not(:disabled), input:not(:disabled), textarea:not(:disabled)')
        if (!controls?.length) return
        const first = controls[0]
        const last = controls[controls.length - 1]
        if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus() }
        else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus() }
      }
    }
    document.addEventListener('keydown', escape)
    return () => { document.removeEventListener('keydown', escape); previousFocus?.focus() }
  }, [editing, saving])

  const open = (storage: Storage | null) => {
    setName(storage?.name ?? '')
    setDescription(storage?.description ?? '')
    setFormError('')
    setEditing(storage)
  }

  const save = async (event: React.FormEvent) => {
    event.preventDefault()
    setSaving(true)
    setFormError('')
    try {
      const client = createAgentAPIProxyClientFromStorage()
      if (editing) await client.updateStorage(editing.id, { name: name.trim(), description })
      else await client.createStorage({ ...getScopeParams(), name: name.trim(), description, kind: 'object_snapshot' })
      setEditing(undefined)
      setRefresh(value => value + 1)
    } catch (err) {
      setFormError(err instanceof Error ? err.message : 'Storage の保存に失敗しました')
    } finally { setSaving(false) }
  }

  const remove = async (storage: Storage) => {
    if (!window.confirm(`「${storage.name}」を削除しますか？ この Storage を使うプロファイルやセッションから利用できなくなります。`)) return
    setDeleting(storage.id)
    try {
      await createAgentAPIProxyClientFromStorage().deleteStorage(storage.id)
      setStorages(previous => previous.filter(item => item.id !== storage.id))
    } catch (err) { setError(err instanceof Error ? err.message : 'Storage の削除に失敗しました') }
    finally { setDeleting(null) }
  }

  return <main className="cc-page">
    <TopBar title="Storage" showSettingsButton><div className="md:hidden"><NavigationTabs /></div></TopBar>
    <div className="flex">
      <aside className="hidden w-64 shrink-0 border-r border-slate-200 bg-white p-4 md:block dark:border-slate-800 dark:bg-slate-900">
        <NavigationTabs />
        <p className="mt-4 px-1 text-xs leading-5 text-slate-500 dark:text-slate-400">Session ProfileでStorageとマウント先を選ぶと、セッション間でファイルを共有できます。</p>
      </aside>
      <section className="min-w-0 flex-1"><div className="cc-page__content max-w-5xl">
        <PageIntro title={<span className="flex items-center gap-3"><Database className="h-7 w-7 text-teal-700 dark:text-teal-300" />Storage</span>} description="Session Profileに接続して、複数のセッションで同じファイルを引き継ぎます。最後に保存された内容が現在のrevisionになります。">
          <button className={actionClass('primary')} onClick={() => open(null)}><Plus size={18} />新しい Storage</button>
        </PageIntro>
        {error && <Alert tone="danger" className="mb-5">{error}<button className={actionClass('quiet', 'ml-2')} onClick={() => setRefresh(value => value + 1)}>再読み込み</button></Alert>}
        {loading ? <div className="flex justify-center py-20" role="status"><LoaderCircle className="h-7 w-7 animate-spin text-teal-700" aria-label="読み込み中" /></div> : !error && storages.length === 0 ? <EmptyState title="Storage はまだありません" description="新しいStorageを作成し、Session Profileへ追加してください。"><Database className="mx-auto mb-4 h-8 w-8 text-slate-400" /></EmptyState> :
          <ResourceList aria-label="Storage一覧">{storages.map(storage => {
            const state = storageState(storage.state)
            return <ResourceRow key={storage.id} actions={<><button onClick={() => open(storage)} className={actionClass('quiet')}><Pencil size={15} />編集</button><button disabled={deleting !== null} onClick={() => remove(storage)} className={actionClass('danger')}><Trash2 size={15} />{deleting === storage.id ? '削除中…' : '削除'}</button></>}>
              <div className="min-w-0">
                <div className="flex items-center gap-3"><span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-md bg-[var(--cc-color-accent-soft)] text-[var(--cc-color-accent)]"><Database className="h-4 w-4" /></span><h2 className="break-words font-semibold text-[var(--cc-color-text)]">{storage.name}</h2><StatusPill tone={state.tone} progress={state.progress}>{state.label}</StatusPill></div>
                {storage.description && <p className="mt-2 whitespace-pre-wrap break-words text-sm text-[var(--cc-color-text-muted)]">{storage.description}</p>}
                <div className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-xs text-[var(--cc-color-text-muted)]"><span>{storage.file_count} ファイル</span><span>Revision {storage.revision}</span><span>更新 {new Date(storage.updated_at).toLocaleString()}</span></div>
              </div>
            </ResourceRow>
          })}</ResourceList>}
      </div></section>
    </div>
    {editing !== undefined && <div className="fixed inset-0 z-50 flex items-center justify-center p-4 bg-black/50">
      <div ref={dialogRef} role="dialog" aria-modal="true" aria-labelledby="storage-title" className="w-full max-w-lg max-h-[90dvh] overflow-y-auto rounded-xl bg-white dark:bg-gray-800 p-6 shadow-xl">
        <div className="flex justify-between items-center mb-6"><h2 id="storage-title" className="text-lg font-semibold">{editing ? 'Storage を編集' : '新しい Storage'}</h2><button aria-label="閉じる" disabled={saving} onClick={() => setEditing(undefined)}><X size={20} /></button></div>
        <form onSubmit={save} className="space-y-4">
          {formError && <p role="alert" className="text-red-600 dark:text-red-400">{formError}</p>}
          <label className="block text-sm">名前<input autoFocus required value={name} onChange={event => setName(event.target.value)} className={`${field} mt-1`} /></label>
          <label className="block text-sm">説明<textarea value={description} onChange={event => setDescription(event.target.value)} rows={3} className={`${field} mt-1`} /></label>
          <p className="text-sm text-gray-500 dark:text-gray-400">共有範囲: {editing?.scope === 'team' ? editing.team_id : editing ? '個人' : getScopeParams().team_id ?? '個人'}</p>
          <div className="flex justify-end gap-3 pt-3"><button type="button" disabled={saving} onClick={() => setEditing(undefined)} className={actionClass('secondary')}>キャンセル</button><button disabled={saving || !name.trim()} className={actionClass('primary')}>{saving ? '保存中…' : '保存'}</button></div>
        </form>
      </div>
    </div>}
  </main>
}
