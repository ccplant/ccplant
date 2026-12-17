'use client'

import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { createPortal } from 'react-dom'
import { X } from 'lucide-react'
import { Alert, actionClass } from '@/design-system'
import { createAgentAPIProxyClientFromStorage } from '../../lib/agentapi-proxy-client'
import type { Storage } from '../../types/storage'

const field = 'mt-1 w-full rounded-lg border border-gray-300 bg-white px-3 py-2 dark:border-gray-600 dark:bg-gray-700'

export default function StorageEditorDialog({ storage, scope, teamId, onClose, onSaved }: {
  storage?: Storage
  scope: Storage['scope']
  teamId?: string
  onClose: () => void
  onSaved: (storage: Storage) => void
}) {
  const dialogRef = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  const [name, setName] = useState(storage?.name ?? '')
  const [description, setDescription] = useState(storage?.description ?? '')
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    dialogRef.current?.showModal()
  }, [])

  const close = () => {
    dialogRef.current?.close()
    onClose()
  }

  const save = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    event.stopPropagation()
    if (saving || !name.trim()) return
    setSaving(true)
    setError('')
    try {
      const client = createAgentAPIProxyClientFromStorage()
      const metadata = { name: name.trim(), description }
      const saved = storage
        ? await client.updateStorage(storage.id, metadata)
        : await client.createStorage({ ...metadata, scope, ...(teamId ? { team_id: teamId } : {}), kind: 'object_snapshot' })
      dialogRef.current?.close()
      onSaved(saved)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Storage の保存に失敗しました')
    } finally {
      setSaving(false)
    }
  }

  return createPortal(
    <dialog
      ref={dialogRef}
      aria-labelledby={titleId}
      onCancel={event => { event.preventDefault(); if (!saving) close() }}
      className="m-auto max-h-[90dvh] w-[calc(100%_-_2rem)] max-w-lg overflow-y-auto rounded-xl bg-white p-6 text-gray-900 shadow-xl backdrop:bg-black/50 dark:bg-gray-800 dark:text-white"
    >
      <div className="mb-6 flex items-center justify-between">
        <h2 id={titleId} className="text-lg font-semibold">{storage ? 'Storage を編集' : '新しい Storage'}</h2>
        <button type="button" aria-label="閉じる" disabled={saving} onClick={close} className={actionClass('quiet')}><X size={20} /></button>
      </div>
      <form onSubmit={save} className="space-y-4">
        {error && <Alert tone="danger">{error}</Alert>}
        <label className="block text-sm">名前<input autoFocus required value={name} onChange={event => setName(event.target.value)} className={field} /></label>
        <label className="block text-sm">説明<textarea value={description} onChange={event => setDescription(event.target.value)} rows={3} className={field} /></label>
        <p className="text-sm text-gray-500 dark:text-gray-400">共有範囲: {scope === 'team' ? teamId : '個人'}</p>
        <div className="flex justify-end gap-3 pt-3">
          <button type="button" disabled={saving} onClick={close} className={actionClass('secondary')}>キャンセル</button>
          <button type="submit" disabled={saving || !name.trim()} className={actionClass('primary')}>{saving ? '保存中…' : '保存'}</button>
        </div>
      </form>
    </dialog>,
    document.body,
  )
}
