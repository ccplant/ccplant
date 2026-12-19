'use client'

import { useEffect, useId, useState } from 'react'
import { createAgentAPIProxyClientFromStorage } from '@/lib/agentapi-proxy-client'
import type { ResourceScope } from '@/types/agentapi'
import type { CreateSandboxPolicyRequest, SandboxPolicy, UpdateSandboxPolicyRequest } from '@/types/sandbox_policy'

interface SandboxPolicySettingsPanelProps {
  onClose: () => void
  onSuccess: (policy: SandboxPolicy) => void
  scope: { scope: ResourceScope; team_id?: string }
  editing?: SandboxPolicy | null
}

export default function SandboxPolicySettingsPanel({ onClose, onSuccess, editing, scope }: SandboxPolicySettingsPanelProps) {
  const formId = useId()
  const [activeTab, setActiveTab] = useState<'basic' | 'domains' | 'evaluation'>('basic')
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [mode, setMode] = useState<'allowlist' | 'denylist'>('allowlist')
  const [domains, setDomains] = useState('')
  const [countMode, setCountMode] = useState(false)
  const [isSubmitting, setIsSubmitting] = useState(false)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    if (editing) {
      setName(editing.name)
      setDescription(editing.description ?? '')
      if (editing.allowed_domains && editing.allowed_domains.length > 0) {
        setMode('allowlist')
        setDomains(editing.allowed_domains.join('\n'))
      } else if (editing.denied_domains && editing.denied_domains.length > 0) {
        setMode('denylist')
        setDomains(editing.denied_domains.join('\n'))
      } else {
        setMode('allowlist')
        setDomains('')
      }
      setCountMode(editing.count_mode ?? false)
    } else {
      setName('')
      setDescription('')
      setMode('allowlist')
      setDomains('')
      setCountMode(false)
    }
    setError(null)
    setActiveTab('basic')
  }, [editing])

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!name.trim()) { setError('名前は必須です'); return }
    setIsSubmitting(true)
    try {
      const client = createAgentAPIProxyClientFromStorage()
      const domainList = domains.split('\n').map((d) => d.trim()).filter(Boolean)
      if (editing) {
        const data: UpdateSandboxPolicyRequest = {
          name: name.trim(),
          description: description.trim() || undefined,
          ...(mode === 'allowlist' ? { allowed_domains: domainList, denied_domains: [] } : { denied_domains: domainList, allowed_domains: [] }),
          count_mode: countMode,
        }
        onSuccess(await client.updateSandboxPolicy(editing.id, data))
      } else {
        const data: CreateSandboxPolicyRequest = {
          name: name.trim(),
          description: description.trim() || undefined,
          ...(mode === 'allowlist' ? { allowed_domains: domainList } : { denied_domains: domainList }),
          count_mode: countMode,
          ...scope,
        }
        onSuccess(await client.createSandboxPolicy(data))
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : '保存に失敗しました')
    } finally {
      setIsSubmitting(false)
    }
  }

  const tabs = [
    {
      id: 'basic' as const,
      label: '基本設定',
      description: '名前と説明',
    },
    {
      id: 'domains' as const,
      label: 'ドメイン',
      description: mode === 'allowlist' ? '許可リスト' : '拒否リスト',
    },
    {
      id: 'evaluation' as const,
      label: '評価',
      description: countMode ? 'カウントのみ' : '通常適用',
    },
  ]

  return (
    <div className="space-y-5">
      <div className="flex flex-col gap-4 sm:flex-row sm:items-start sm:justify-between">
        <div className="min-w-0">
          <button
            type="button"
            onClick={onClose}
            className="mb-3 inline-flex items-center gap-1.5 text-sm font-medium text-gray-500 hover:text-gray-800 dark:text-gray-400 dark:hover:text-gray-200"
          >
            <svg className="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M15 19l-7-7 7-7" />
            </svg>
            戻る
          </button>
          <h1 className="text-xl font-bold text-gray-900 dark:text-white">
            {editing ? 'サンドボックスポリシーを編集' : '新しいサンドボックスポリシー'}
          </h1>
          <p className="mt-1 text-sm text-gray-500 dark:text-gray-400">
            ネットワークフィルターの対象ドメインと適用方法を設定します。
          </p>
        </div>
        <div className="grid grid-cols-2 gap-2 sm:flex sm:shrink-0 sm:items-center">
          <button type="button" onClick={onClose} disabled={isSubmitting} className="px-4 py-2 text-sm text-gray-700 dark:text-gray-300 bg-white dark:bg-gray-800 border border-gray-300 dark:border-gray-600 rounded-lg hover:bg-gray-50 dark:hover:bg-gray-700 transition-colors disabled:opacity-50">
            キャンセル
          </button>
          <button type="submit" form={formId} disabled={isSubmitting} className="px-4 py-2 text-sm text-white bg-blue-600 hover:bg-blue-700 rounded-lg transition-colors disabled:opacity-50">
            {isSubmitting ? '保存中...' : editing ? '保存' : '作成'}
          </button>
        </div>
      </div>

      <div className="grid gap-5 lg:grid-cols-[220px_minmax(0,1fr)]">
        <aside className="lg:sticky lg:top-20 lg:self-start">
          <div className="rounded-lg border border-gray-200 bg-white p-2 dark:border-gray-700 dark:bg-gray-800">
            <nav className="grid grid-cols-3 gap-2 lg:grid-cols-1" aria-label="サンドボックスポリシー設定">
              {tabs.map((tab) => (
                <button
                  key={tab.id}
                  type="button"
                  onClick={() => setActiveTab(tab.id)}
                  className={`min-w-0 rounded-md px-3 py-2 text-left transition-colors ${
                    activeTab === tab.id
                      ? 'bg-blue-50 text-blue-700 dark:bg-blue-900/30 dark:text-blue-200'
                      : 'text-gray-600 hover:bg-gray-50 hover:text-gray-900 dark:text-gray-400 dark:hover:bg-gray-700 dark:hover:text-gray-100'
                  }`}
                >
                  <span className="block truncate text-sm font-medium">{tab.label}</span>
                  <span className="mt-0.5 block truncate text-xs opacity-75">{tab.description}</span>
                </button>
              ))}
            </nav>
          </div>
        </aside>

        <form id={formId} onSubmit={handleSubmit} className="min-w-0 rounded-lg border border-gray-200 bg-white dark:border-gray-700 dark:bg-gray-800">
          {error && (
            <div className="mx-5 mt-5 rounded-lg border border-red-200 bg-red-50 p-3 dark:border-red-800 dark:bg-red-900/20">
              <p className="text-sm text-red-700 dark:text-red-400">{error}</p>
            </div>
          )}

          {activeTab === 'basic' && (
            <section className="space-y-5 p-5 md:p-6">
              <div>
                <h2 className="text-base font-semibold text-gray-900 dark:text-white">基本設定</h2>
                <p className="mt-1 text-sm text-gray-500 dark:text-gray-400">一覧やセッションプロファイルで識別するための情報です。</p>
              </div>
              <div>
                <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                  名前 <span className="text-red-500">*</span>
                </label>
                <input
                  type="text"
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  placeholder="例: github-access"
                  className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm bg-white dark:bg-gray-700 text-gray-900 dark:text-white focus:outline-none focus:ring-2 focus:ring-blue-500"
                  required
                />
              </div>
              <div>
                <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">説明</label>
                <input
                  type="text"
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
                  placeholder="例: GitHub と npm へのアクセスを許可"
                  className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm bg-white dark:bg-gray-700 text-gray-900 dark:text-white focus:outline-none focus:ring-2 focus:ring-blue-500"
                />
              </div>
            </section>
          )}

          {activeTab === 'domains' && (
            <section className="space-y-5 p-5 md:p-6">
              <div>
                <h2 className="text-base font-semibold text-gray-900 dark:text-white">ドメイン</h2>
                <p className="mt-1 text-sm text-gray-500 dark:text-gray-400">許可または拒否するドメインを 1 行ずつ指定します。</p>
              </div>
              <div>
                <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-2">モード</label>
                <div className="grid gap-3 sm:grid-cols-2">
                  {(['allowlist', 'denylist'] as const).map((m) => (
                    <label
                      key={m}
                      className={`flex cursor-pointer items-start gap-3 rounded-lg border p-3 transition-colors ${
                        mode === m
                          ? 'border-blue-400 bg-blue-50 dark:border-blue-600 dark:bg-blue-900/20'
                          : 'border-gray-200 hover:border-gray-300 dark:border-gray-600 dark:hover:border-gray-500'
                      }`}
                    >
                      <input type="radio" value={m} checked={mode === m} onChange={() => setMode(m)} className="mt-0.5 h-4 w-4 text-blue-600 focus:ring-blue-500" />
                      <span>
                        <span className="block text-sm font-medium text-gray-800 dark:text-gray-200">
                          {m === 'allowlist' ? '許可リスト' : '拒否リスト'}
                        </span>
                        <span className="mt-0.5 block text-xs text-gray-500 dark:text-gray-400">
                          {m === 'allowlist' ? '指定したドメインまたは HTTP パスのみ許可します' : '指定したドメインをブロックします'}
                        </span>
                      </span>
                    </label>
                  ))}
                </div>
              </div>
              <div>
                <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                  ドメインリスト <span className="text-gray-400 font-normal">（ワイルドカード *.example.com 可）</span>
                </label>
                <textarea
                  value={domains}
                  onChange={(e) => setDomains(e.target.value)}
                  placeholder={mode === 'allowlist' ? 'github.com\n*.github.com\nexample.com/api' : 'example.com\nbad-domain.com'}
                  rows={12}
                  className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm bg-white dark:bg-gray-700 text-gray-900 dark:text-white focus:outline-none focus:ring-2 focus:ring-blue-500 font-mono resize-y"
                />
                {mode === 'allowlist' && (
                  <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">
                    example.com/api は HTTP の /api とその配下を許可します。HTTPS の接続を許可するにはホスト名だけを指定してください。
                  </p>
                )}
              </div>
            </section>
          )}

          {activeTab === 'evaluation' && (
            <section className="space-y-5 p-5 md:p-6">
              <div>
                <h2 className="text-base font-semibold text-gray-900 dark:text-white">評価</h2>
                <p className="mt-1 text-sm text-gray-500 dark:text-gray-400">ポリシーを実際にブロックへ反映するか、記録だけにするかを選びます。</p>
              </div>
              <label className="flex cursor-pointer items-start gap-3 rounded-lg border border-gray-200 p-4 dark:border-gray-600">
                <input
                  type="checkbox"
                  checked={countMode}
                  onChange={(e) => setCountMode(e.target.checked)}
                  className="mt-0.5 h-4 w-4 rounded border-gray-300 dark:border-gray-600 text-blue-600 focus:ring-blue-500 cursor-pointer"
                />
                <div>
                  <span className="text-sm font-medium text-gray-700 dark:text-gray-300">カウントモード</span>
                  <p className="text-xs text-gray-500 dark:text-gray-400 mt-0.5">
                    ポリシーを評価してブロック対象ドメインを記録するが、トラフィックは実際にはブロックしない。本番適用前の監査に利用できる。
                  </p>
                </div>
              </label>
            </section>
          )}

          <div className="grid grid-cols-2 gap-3 border-t border-gray-200 px-5 py-4 dark:border-gray-700 sm:flex sm:items-center sm:justify-end">
            <button type="button" onClick={onClose} disabled={isSubmitting} className="px-4 py-2 text-sm text-gray-700 dark:text-gray-300 bg-white dark:bg-gray-700 border border-gray-300 dark:border-gray-600 rounded-lg hover:bg-gray-50 dark:hover:bg-gray-600 transition-colors disabled:opacity-50">
              キャンセル
            </button>
            <button type="submit" disabled={isSubmitting} className="px-4 py-2 text-sm text-white bg-blue-600 hover:bg-blue-700 rounded-lg transition-colors disabled:opacity-50">
              {isSubmitting ? '保存中...' : editing ? '保存' : '作成'}
            </button>
          </div>
        </form>
      </div>
    </div>
  )
}
