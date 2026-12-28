'use client'

import { useState, useEffect, useCallback } from 'react'
import {
  API_TOKEN_PERMISSIONS,
  API_TOKEN_SESSION_TASK_RUNNER_ROLE,
  API_TOKEN_PERMISSION_LABELS,
  ApiTokenPermission,
  ApiTokenRole,
  ApiTokenScope,
  CreateApiTokenRequest,
  CreateApiTokenResponse,
} from '../../types/api_token'
import { createAgentAPIProxyClientFromStorage } from '../../lib/agentapi-proxy-client'

interface ApiTokenCreateModalProps {
  isOpen: boolean
  scope: ApiTokenScope
  teamId?: string
  onClose: () => void
  onCreated: (response: CreateApiTokenResponse) => void
}

/** Expiry choices in days; `null` means no expiration. */
const EXPIRY_OPTIONS: Array<{ label: string; days: number | null }> = [
  { label: '30日', days: 30 },
  { label: '90日', days: 90 },
  { label: '365日', days: 365 },
  { label: '無期限', days: null },
]

const NAME_MAX_LENGTH = 64

export default function ApiTokenCreateModal({
  isOpen,
  scope,
  teamId,
  onClose,
  onCreated,
}: ApiTokenCreateModalProps) {
  const [name, setName] = useState('')
  const [selectedRoles, setSelectedRoles] = useState<string[]>([])
  const [roles, setRoles] = useState<ApiTokenRole[] | null>(null)
  const [roleLoadError, setRoleLoadError] = useState(false)
  const [roleSearch, setRoleSearch] = useState('')
  const [selectedPermissions, setSelectedPermissions] = useState<string[]>([])
  const [expiryDays, setExpiryDays] = useState<number | null>(30)
  const [isSubmitting, setIsSubmitting] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const resetForm = useCallback(() => {
    setName('')
    setSelectedRoles([])
    setRoleSearch('')
    setSelectedPermissions([])
    setExpiryDays(30)
    setError(null)
  }, [])

  useEffect(() => {
    if (isOpen) resetForm()
  }, [isOpen, resetForm])

  useEffect(() => {
    if (!isOpen) return
    let cancelled = false
    async function loadRoles() {
      try {
        const catalog = await createAgentAPIProxyClientFromStorage().getApiTokenRoles()
        if (!cancelled) {
          setRoles(catalog)
          setRoleLoadError(false)
        }
      } catch {
        if (!cancelled) {
          setRoles([])
          setRoleLoadError(true)
        }
      }
    }
    void loadRoles()
    return () => { cancelled = true }
  }, [isOpen])

  // ESC to close
  useEffect(() => {
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && isOpen && !isSubmitting) onClose()
    }
    if (isOpen) document.addEventListener('keydown', handleKeyDown)
    return () => document.removeEventListener('keydown', handleKeyDown)
  }, [isOpen, onClose, isSubmitting])

  const togglePermission = (perm: ApiTokenPermission) => {
    setSelectedPermissions((prev) =>
      prev.includes(perm) ? prev.filter((p) => p !== perm) : [...prev, perm]
    )
  }

  const taskRunnerSelected = selectedRoles.includes(API_TOKEN_SESSION_TASK_RUNNER_ROLE)
  const taskRunner = roles?.find((role) => role.id === API_TOKEN_SESSION_TASK_RUNNER_ROLE)
  const resourceRoles = new Map<string, ApiTokenRole[]>()
  const search = roleSearch.trim().toLowerCase()
  for (const role of roles ?? []) {
    if (role.id === API_TOKEN_SESSION_TASK_RUNNER_ROLE || (scope === 'team' && role.resource === 'personal-api-key')) continue
    if (!role.resource_label.toLowerCase().includes(search) && !role.resource.includes(search)) continue
    const group = resourceRoles.get(role.resource) ?? []
    group.push(role)
    resourceRoles.set(role.resource, group)
  }

  function selectRole(id: string, checked: boolean) {
    if (id === API_TOKEN_SESSION_TASK_RUNNER_ROLE && checked) {
      setSelectedRoles([id])
      setSelectedPermissions([])
      return
    }
    setSelectedRoles((current) => checked ? [...current, id] : current.filter((role) => role !== id))
  }
  const trimmedName = name.trim()
  const nameValid = trimmedName.length >= 1 && trimmedName.length <= NAME_MAX_LENGTH
  const canSubmit = nameValid && !isSubmitting

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!nameValid) {
      setError('トークン名は1〜64文字で入力してください')
      return
    }

    // For team scope, teamId is required and fixed by the parent section.
    if (scope === 'team' && !teamId) {
      setError('チームが選択されていません')
      return
    }

    let expires_at: string | null = null
    if (expiryDays !== null) {
      const d = new Date()
      d.setDate(d.getDate() + expiryDays)
      expires_at = d.toISOString()
    }

    const payload: CreateApiTokenRequest = {
      name: trimmedName,
      scope,
      team_id: scope === 'team' ? teamId : undefined,
      roles: selectedRoles.length > 0 ? selectedRoles : undefined,
      permissions: selectedPermissions.length > 0 ? selectedPermissions : undefined,
      expires_at,
    }

    try {
      setIsSubmitting(true)
      setError(null)
      const client = createAgentAPIProxyClientFromStorage()
      const response = await client.createApiToken(payload)
      // Clear sensitive form state before handing off.
      resetForm()
      onCreated(response)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'トークンの作成に失敗しました')
    } finally {
      setIsSubmitting(false)
    }
  }

  if (!isOpen) return null

  return (
    <div className="fixed inset-0 bg-black bg-opacity-50 flex items-center justify-center z-50 p-4">
      <div className="bg-white dark:bg-gray-800 rounded-lg w-full max-w-lg shadow-xl overflow-hidden">
        {/* Header */}
        <div className="flex items-center justify-between px-6 py-4 border-b border-gray-200 dark:border-gray-700">
          <h2 className="text-lg font-semibold text-gray-900 dark:text-white">
            {scope === 'team' ? 'チーム API トークンを作成' : 'API トークンを作成'}
          </h2>
          <button
            type="button"
            onClick={onClose}
            disabled={isSubmitting}
            className="text-gray-400 hover:text-gray-600 dark:hover:text-gray-300 disabled:opacity-50"
            aria-label="閉じる"
          >
            <svg className="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
            </svg>
          </button>
        </div>

        <form onSubmit={handleSubmit} className="px-6 py-4 space-y-4 max-h-[75vh] overflow-y-auto">
          {error && (
            <div className="bg-red-50 dark:bg-red-900/20 border border-red-200 dark:border-red-800 rounded-md p-3 text-sm text-red-700 dark:text-red-400">
              {error}
            </div>
          )}

          {/* Name */}
          <div>
            <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
              トークン名 <span className="text-red-500">*</span>
            </label>
            <input
              type="text"
              value={name}
              onChange={(e) => setName(e.target.value)}
              maxLength={NAME_MAX_LENGTH}
              placeholder="例: CI 用トークン"
              className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-md bg-white dark:bg-gray-700 text-gray-900 dark:text-white placeholder-gray-400 focus:outline-none focus:ring-2 focus:ring-blue-500 text-sm"
              required
              autoFocus
            />
            <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">
              {trimmedName.length}/{NAME_MAX_LENGTH} 文字
            </p>
          </div>

          {/* Scope (informational, fixed) */}
          <div>
            <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
              スコープ
            </label>
            <div className="px-3 py-2 text-sm bg-gray-50 dark:bg-gray-700/50 border border-gray-200 dark:border-gray-600 rounded-md text-gray-700 dark:text-gray-300">
              {scope === 'team' ? (
                <>チーム (Team) — {teamId || '未選択'}</>
              ) : (
                <>パーソナル (Personal)</>
              )}
            </div>
          </div>

          <fieldset className="space-y-2" disabled={isSubmitting}>
            <legend className="text-sm font-medium text-gray-700 dark:text-gray-300">ロール</legend>
            <p className="text-xs text-gray-500 dark:text-gray-400">
              ロールと個別権限を組み合わせて付与できます。どちらも未選択の場合は既定の権限が適用されます。
            </p>
            {roleLoadError && <p role="status" className="text-sm text-red-700 dark:text-red-400">ロール一覧を取得できませんでした。個別権限は選択できます。</p>}
            {roles === null && <p role="status" className="text-sm">ロールを読み込み中…</p>}
            {taskRunner && (
              <label className="flex items-start gap-2 text-sm text-gray-700 dark:text-gray-300">
                <input
                  type="checkbox"
                  checked={taskRunnerSelected}
                  onChange={(event) => selectRole(taskRunner.id, event.currentTarget.checked)}
                  className="mt-1"
                />
                <span>
                  {taskRunner.label}
                  <span className="block text-xs text-gray-500 dark:text-gray-400">稼働中のセッションへのメッセージ送信と許可済みセッションの状態・履歴の参照。単独で指定します。</span>
                </span>
              </label>
            )}
            {!!roles?.length && (
              <>
                <input
                  type="search"
                  aria-label="ロールのリソースを検索"
                  placeholder="リソースを検索"
                  value={roleSearch}
                  onChange={(event) => setRoleSearch(event.currentTarget.value)}
                  className="w-full px-3 py-2 text-sm rounded-md border border-gray-300 dark:border-gray-600 dark:bg-gray-700"
                />
                {resourceRoles.size === 0 && <p className="text-sm">該当するリソースがありません。</p>}
                <div className="max-h-56 overflow-y-auto space-y-2">
                  {[...resourceRoles].map(([resource, group]) => (
                    <details key={resource} className="rounded-md border border-gray-200 dark:border-gray-700 p-2 text-sm">
                      <summary className="cursor-pointer">
                        {group[0].resource_label}
                        {group.some(({ id }) => selectedRoles.includes(id)) && '（選択済み）'}
                      </summary>
                      {group.map(({ id, label, permissions }) => (
                        <div key={id} className="mt-2">
                          <label className="flex items-center gap-2">
                            <input
                              type="checkbox"
                              checked={selectedRoles.includes(id)}
                              disabled={taskRunnerSelected}
                              onChange={(event) => selectRole(id, event.currentTarget.checked)}
                            />
                            {label}
                          </label>
                          <details className="ml-5 text-xs text-gray-500 dark:text-gray-400">
                            <summary className="cursor-pointer">{id} の権限</summary>
                            <ul className="list-disc pl-4">
                              {permissions.map((permission) => <li key={permission}><code>{permission}</code></li>)}
                            </ul>
                          </details>
                        </div>
                      ))}
                    </details>
                  ))}
                </div>
              </>
            )}
          </fieldset>

          {/* Permissions */}
          {!taskRunnerSelected && <details>
            <summary className="cursor-pointer text-sm font-medium text-gray-700 dark:text-gray-300">
              個別権限{selectedPermissions.length > 0 ? `（${selectedPermissions.length} 件選択）` : ''}
            </summary>
            <div className="space-y-2 mt-2">
              {API_TOKEN_PERMISSIONS.filter((perm) => scope !== 'team' || !perm.startsWith('personal_api_key:')).map((perm) => (
                <label
                  key={perm}
                  className="flex items-center gap-2 cursor-pointer text-sm text-gray-700 dark:text-gray-300"
                >
                  <input
                    type="checkbox"
                    checked={selectedPermissions.includes(perm)}
                    onChange={() => togglePermission(perm)}
                    className="w-4 h-4 text-blue-600 border-gray-300 rounded focus:ring-blue-500"
                  />
                  <span>{API_TOKEN_PERMISSION_LABELS[perm]}</span>
                </label>
              ))}
            </div>
          </details>}

          {/* Expiry */}
          <div>
            <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-2">
              有効期限
            </label>
            <div className="flex flex-wrap gap-2">
              {EXPIRY_OPTIONS.map((opt) => {
                const active = expiryDays === opt.days
                return (
                  <button
                    key={opt.label}
                    type="button"
                    onClick={() => setExpiryDays(opt.days)}
                    className={`px-3 py-1.5 text-sm rounded-md border transition-colors ${
                      active
                        ? 'bg-blue-600 text-white border-blue-600'
                        : 'bg-white dark:bg-gray-700 text-gray-700 dark:text-gray-300 border-gray-300 dark:border-gray-600 hover:border-blue-400'
                    }`}
                  >
                    {opt.label}
                  </button>
                )
              })}
            </div>
          </div>
        </form>

        {/* Footer */}
        <div className="flex justify-end gap-3 px-6 py-4 border-t border-gray-200 dark:border-gray-700">
          <button
            type="button"
            onClick={onClose}
            disabled={isSubmitting}
            className="px-4 py-2 text-sm text-gray-700 dark:text-gray-300 bg-gray-100 dark:bg-gray-700 hover:bg-gray-200 dark:hover:bg-gray-600 rounded-md transition-colors disabled:opacity-50"
          >
            キャンセル
          </button>
          <button
            type="submit"
            form=""
            onClick={handleSubmit}
            disabled={!canSubmit}
            className="px-4 py-2 text-sm text-white bg-blue-600 hover:bg-blue-700 disabled:opacity-50 rounded-md transition-colors inline-flex items-center gap-2"
          >
            {isSubmitting && (
              <svg className="w-4 h-4 animate-spin" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15" />
              </svg>
            )}
            {isSubmitting ? '作成中...' : '作成'}
          </button>
        </div>
      </div>
    </div>
  )
}