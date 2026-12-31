'use client'

import { useState } from 'react'
import { Check, Copy } from 'lucide-react'
import { ExternalSessionManagerConfig } from '@/types/settings'
import { ItemList, ItemListEmpty, ItemListRow, RowAction, StatusBadge } from './ui/ItemList'

interface ExternalSessionManagerListProps {
  managers: ExternalSessionManagerConfig[]
  onChange: (managers: ExternalSessionManagerConfig[]) => void
  /** 保存直後に一度だけ表示できる接続トークン */
  revealedTokens: Record<string, string>
  onRegenerate: (esmId: string) => void
  regeneratingEsmId: string | null
}

interface EditForm {
  name: string
}

const buildStartCommand = (token: string): string =>
  [
    'SESSION_MANAGER_ENABLED=true',
    'SESSION_MANAGER_UPSTREAM_URL=<parent-proxy-url>',
    `SESSION_MANAGER_CONNECTION_TOKEN=${token}`,
    `SESSION_MANAGER_HMAC_SECRET=${token}`,
    'AGENTAPI_K8S_SESSION_PROVISIONER_PROXY_URL=<external-session-manager-url>',
    'agentapi-proxy server',
  ].join(' ')

export function ExternalSessionManagerList({
  managers,
  onChange,
  revealedTokens,
  onRegenerate,
  regeneratingEsmId,
}: ExternalSessionManagerListProps) {
  const [editingIndex, setEditingIndex] = useState<number | null>(null)
  const [editForm, setEditForm] = useState<EditForm>({
    name: '',
  })
  const [copiedId, setCopiedId] = useState<string | null>(null)

  const startEdit = (index: number) => {
    const manager = managers[index]
    setEditingIndex(index)
    setEditForm({
      name: manager.name,
    })
  }

  const saveEdit = () => {
    if (editingIndex === null || !editForm.name.trim()) return
    onChange(
      managers.map((manager, index) =>
        index === editingIndex
          ? {
              ...manager,
              name: editForm.name.trim(),
            }
          : manager
      )
    )
    setEditingIndex(null)
  }

  const remove = (index: number) => {
    onChange(managers.filter((_, current) => current !== index))
    if (editingIndex === index) setEditingIndex(null)
  }

  const copy = async (key: string, text: string) => {
    await navigator.clipboard.writeText(text)
    setCopiedId(key)
    setTimeout(() => setCopiedId(null), 2000)
  }

  if (managers.length === 0) {
    return (
      <ItemList>
        <ItemListEmpty>External Session Manager は登録されていません</ItemListEmpty>
      </ItemList>
    )
  }

  return (
    <ItemList>
      {managers.map((manager, index) => {
        const token = manager.id ? revealedTokens[manager.id] : undefined
        const isEditing = editingIndex === index
        const heartbeatAge = manager.last_heartbeat_at
          ? Date.now() - new Date(manager.last_heartbeat_at).getTime()
          : Number.POSITIVE_INFINITY
        const heartbeatOnline = heartbeatAge < 45_000

        return (
          <ItemListRow
            key={manager.id || index}
            name={manager.name}
            meta={manager.id}
            badges={
              <>
                {(manager.has_connection_token || token) && (
                  <StatusBadge tone="green">token 設定済み</StatusBadge>
                )}
                <StatusBadge tone={heartbeatOnline ? 'green' : 'amber'}>
                  {heartbeatOnline ? 'Heartbeat 正常' : 'Heartbeat 未到達'}
                </StatusBadge>
                {manager.version && <StatusBadge tone="blue">v: {manager.version}</StatusBadge>}
                {typeof manager.active_sessions === 'number' && (
                  <StatusBadge tone="violet">稼働 {manager.active_sessions}</StatusBadge>
                )}
              </>
            }
            actions={
              !isEditing && (
                <>
                  <RowAction onClick={() => startEdit(index)}>編集</RowAction>
                  <RowAction
                    onClick={() => manager.id && onRegenerate(manager.id)}
                    disabled={!manager.id || regeneratingEsmId === manager.id}
                    title="接続トークンを再発行して保存"
                  >
                    {regeneratingEsmId === manager.id ? '再発行中...' : '再発行'}
                  </RowAction>
                  <RowAction tone="danger" onClick={() => remove(index)}>
                    削除
                  </RowAction>
                </>
              )
            }
          >
            {isEditing && (
              <div className="mt-3 space-y-3 rounded-md border border-blue-200 bg-blue-50 p-3 dark:border-blue-900 dark:bg-blue-900/10">
                <div>
                  <label className="mb-1 block text-xs font-medium text-gray-700 dark:text-gray-300">
                    名前
                  </label>
                  <input
                    type="text"
                    value={editForm.name}
                    onChange={(e) => setEditForm((prev) => ({ ...prev, name: e.target.value }))}
                    className="w-full rounded-md border border-gray-300 bg-white px-3 py-2 text-sm text-gray-900 focus:outline-none focus:ring-2 focus:ring-blue-500 dark:border-gray-600 dark:bg-gray-800 dark:text-white"
                  />
                </div>
                <div className="flex gap-2">
                  <button
                    type="button"
                    onClick={saveEdit}
                    disabled={!editForm.name.trim()}
                    className="rounded-md bg-blue-600 px-3 py-1.5 text-xs font-medium text-white transition-colors hover:bg-blue-700 disabled:cursor-not-allowed disabled:opacity-50"
                  >
                    更新
                  </button>
                  <button
                    type="button"
                    onClick={() => setEditingIndex(null)}
                    className="rounded-md bg-gray-200 px-3 py-1.5 text-xs text-gray-700 transition-colors hover:bg-gray-300 dark:bg-gray-700 dark:text-gray-300 dark:hover:bg-gray-600"
                  >
                    キャンセル
                  </button>
                </div>
              </div>
            )}

            {token && manager.id && (
              <div className="mt-3 space-y-2 rounded-md border border-emerald-200 bg-emerald-50 p-3 dark:border-emerald-800 dark:bg-emerald-900/10">
                <p className="text-xs text-emerald-700 dark:text-emerald-300">
                  接続トークンは今だけ表示されます。必要な値をコピーしてください。
                </p>
                <div className="flex items-center gap-2">
                  <code className="min-w-0 flex-1 truncate font-mono text-xs text-gray-700 dark:text-gray-200">
                    {token}
                  </code>
                  <button
                    type="button"
                    onClick={() => copy(manager.id!, token)}
                    title="接続トークンをコピー"
                    className="flex-shrink-0 text-blue-600 transition-colors hover:text-blue-700 dark:text-blue-400 dark:hover:text-blue-300"
                  >
                    {copiedId === manager.id ? (
                      <Check className="h-3.5 w-3.5 text-green-500" />
                    ) : (
                      <Copy className="h-3.5 w-3.5" />
                    )}
                  </button>
                </div>
                <button
                  type="button"
                  onClick={() => copy(`${manager.id}:command`, buildStartCommand(token))}
                  className="text-xs text-blue-600 transition-colors hover:text-blue-700 dark:text-blue-400 dark:hover:text-blue-300"
                >
                  {copiedId === `${manager.id}:command`
                    ? '起動コマンドをコピーしました'
                    : 'External Session Manager 起動コマンドをコピー'}
                </button>
              </div>
            )}
          </ItemListRow>
        )
      })}
    </ItemList>
  )
}
