'use client'

import { useEffect, useState } from 'react'
import { Database, LoaderCircle, Plus, Pencil, Trash2 } from 'lucide-react'
import { createAgentAPIProxyClientFromStorage } from '../../lib/agentapi-proxy-client'
import type { CreateStorageRequest, Storage } from '../../types/storage'
import { Alert, EmptyState, ResourceList, ResourceRow, StatusPill, actionClass, type StatusTone } from '@/design-system'
import StorageEditorDialog from './StorageEditorDialog'

function storageState(state: string): { label: string; tone: StatusTone; progress?: boolean } {
  if (state === 'ready' || state === 'active') return { label: '利用可能', tone: 'success' }
  if (state === 'creating' || state === 'syncing' || state === 'deleting') return { label: state === 'deleting' ? '削除中' : '同期中', tone: 'info', progress: true }
  if (state === 'failed' || state === 'error') return { label: 'エラー', tone: 'danger' }
  return { label: state, tone: 'neutral' }
}

export default function StorageManager({ scope, team_id, header }: Pick<CreateStorageRequest, 'scope' | 'team_id'> & {
  header: (action: React.ReactNode) => React.ReactNode
}) {
  const [storages, setStorages] = useState<Storage[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [refresh, setRefresh] = useState(0)
  const [editing, setEditing] = useState<Storage | null | undefined>(undefined)
  const [deleting, setDeleting] = useState<string | null>(null)
  useEffect(() => {
    let current = true
    setLoading(true)
    setError('')
    setEditing(undefined)
    createAgentAPIProxyClientFromStorage().getStorages({ scope, ...(team_id ? { team_id } : {}) })
      .then(result => { if (current) setStorages(result.storages) })
      .catch(err => { if (current) setError(err instanceof Error ? err.message : 'Storage の取得に失敗しました') })
      .finally(() => { if (current) setLoading(false) })
    return () => { current = false }
  }, [scope, team_id, refresh])

  const remove = async (storage: Storage) => {
    if (!window.confirm(`「${storage.name}」を削除しますか？ この Storage を使うプロファイルやセッションから利用できなくなります。`)) return
    setDeleting(storage.id)
    try {
      await createAgentAPIProxyClientFromStorage().deleteStorage(storage.id)
      setStorages(previous => previous.filter(item => item.id !== storage.id))
    } catch (err) { setError(err instanceof Error ? err.message : 'Storage の削除に失敗しました') }
    finally { setDeleting(null) }
  }

  return <>
    {header(<button type="button" className={actionClass('primary')} onClick={() => setEditing(null)}><Plus size={18} />新しい Storage</button>)}
    {error && <Alert tone="danger" className="mb-5">{error}<button className={actionClass('quiet', 'ml-2')} onClick={() => setRefresh(value => value + 1)}>再読み込み</button></Alert>}
    {loading ? <div className="flex justify-center py-20" role="status"><LoaderCircle className="h-7 w-7 animate-spin text-[var(--cc-color-accent)]" aria-label="読み込み中" /></div> : !error && storages.length === 0 ? <EmptyState title="Storage はまだありません" description="新しいStorageを作成し、Session Profileへ追加してください。" icon={<Database />} /> :
      <ResourceList aria-label="Storage一覧">{storages.map(storage => {
        const state = storageState(storage.state)
        return <ResourceRow key={storage.id} actions={<><button onClick={() => setEditing(storage)} className={actionClass('quiet')}><Pencil size={15} />編集</button><button disabled={deleting !== null} onClick={() => remove(storage)} className={actionClass('danger')}><Trash2 size={15} />{deleting === storage.id ? '削除中…' : '削除'}</button></>}>
          <div className="min-w-0">
            <div className="flex items-center gap-3"><Database className="h-4 w-4 shrink-0 text-[var(--cc-color-accent)]" /><h2 className="break-words font-semibold text-[var(--cc-color-text)]">{storage.name}</h2><StatusPill tone={state.tone} progress={state.progress}>{state.label}</StatusPill></div>
            {storage.description && <p className="mt-2 whitespace-pre-wrap break-words text-sm text-[var(--cc-color-text-muted)]">{storage.description}</p>}
            <div className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-xs text-[var(--cc-color-text-muted)]"><span>{storage.file_count} ファイル</span><span>Revision {storage.revision}</span><span>更新 {new Date(storage.updated_at).toLocaleString()}</span></div>
          </div>
        </ResourceRow>
      })}</ResourceList>}
    {editing !== undefined && <StorageEditorDialog
      storage={editing ?? undefined}
      scope={scope}
      teamId={team_id}
      onClose={() => setEditing(undefined)}
      onSaved={() => {
        setEditing(undefined)
        setRefresh(value => value + 1)
      }}
    />}
  </>
}
