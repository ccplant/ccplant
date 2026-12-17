'use client'

import { useEffect, useState } from 'react'
import { Alert, actionClass } from '@/design-system'
import { createAgentAPIProxyClientFromStorage } from '../../lib/agentapi-proxy-client'
import type { Storage, StorageAttachment } from '../../types/storage'
import type { SessionStateConfig } from '../../types/session_profile'
import SessionStateStorageEditor from './SessionStateStorageEditor'
import StorageAttachmentEditor from './StorageAttachmentEditor'
import StorageEditorDialog from './StorageEditorDialog'

export default function ProfileStorageSettings({
  scope, teamId, agentType, sessionState, onSessionStateChange, attachments, onAttachmentsChange,
}: {
  scope: Storage['scope']
  teamId?: string
  agentType?: string
  sessionState: SessionStateConfig
  onSessionStateChange: (value: SessionStateConfig) => void
  attachments: StorageAttachment[]
  onAttachmentsChange: (value: StorageAttachment[]) => void
}) {
  const [storages, setStorages] = useState<Storage[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [retry, setRetry] = useState(0)
  const [editor, setEditor] = useState<{ storage?: Storage; target?: 'state' | 'mount' } | null>(null)

  useEffect(() => {
    let current = true
    setLoading(true)
    setError('')
    createAgentAPIProxyClientFromStorage().getStorages({ scope, team_id: teamId })
      .then(result => { if (current) setStorages(result.storages) })
      .catch(err => { if (current) setError(err instanceof Error ? err.message : 'Storage の取得に失敗しました') })
      .finally(() => { if (current) setLoading(false) })
    return () => { current = false }
  }, [scope, teamId, retry])

  const onSaved = (saved: Storage) => {
    setStorages(current => current.some(storage => storage.id === saved.id)
      ? current.map(storage => storage.id === saved.id ? saved : storage)
      : [...current, saved])
    if (!editor?.storage && editor?.target === 'state') {
      onSessionStateChange({ ...sessionState, storage_id: saved.id })
    }
    if (editor?.target === 'mount') {
      onAttachmentsChange([...attachments, { storage_id: saved.id, mount_path: '', read_only: false }])
    }
    setEditor(null)
  }

  if (loading) return <p role="status">Storage を読み込み中…</p>

  return <div className="space-y-6">
    {error && <Alert tone="danger">{error} <button type="button" className={actionClass('quiet')} onClick={() => setRetry(count => count + 1)}>再試行</button></Alert>}
    <SessionStateStorageEditor
      value={sessionState}
      onChange={onSessionStateChange}
      storages={storages}
      onEditStorage={storage => setEditor({ storage, target: 'state' })}
      agentType={agentType}
    />
    <div className="space-y-4">
      <div>
        <h3 className="mb-1 font-medium">追加のStorageマウント</h3>
        <p className="text-sm text-gray-500 dark:text-gray-400">データセットや共有ファイルを任意のパスへ配置します。</p>
      </div>
      <StorageAttachmentEditor
        value={attachments}
        onChange={onAttachmentsChange}
        storages={storages}
        onEditStorage={storage => setEditor({ storage })}
      />
      <button type="button" className={actionClass('secondary')} onClick={() => setEditor({ target: 'mount' })}>新しい Storage を作成</button>
    </div>
    {editor && <StorageEditorDialog
      storage={editor.storage}
      scope={scope}
      teamId={teamId}
      onClose={() => setEditor(null)}
      onSaved={onSaved}
    />}
  </div>
}
