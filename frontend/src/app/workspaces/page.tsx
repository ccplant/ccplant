'use client'

import { FormEvent, useCallback, useEffect, useState } from 'react'
import Link from 'next/link'
import { useRouter } from 'next/navigation'
import { Archive, Clock3, LoaderCircle, Pencil, Play, Trash2, X } from 'lucide-react'
import TopBar from '../components/TopBar'
import NavigationTabs from '../components/NavigationTabs'
import { useTeamScope } from '../../contexts/TeamScopeContext'
import { createAgentAPIProxyClientFromStorage } from '../../lib/agentapi-proxy-client'
import { Workspace } from '../../types/agentapi'
import { formatDate } from '../../utils/timeUtils'
import { Alert, EmptyState, ResourceList, ResourcePageLayout, ResourcePageMain, ResourceRow, ResourceSidebar, StatusPill, Tag, actionClass } from '@/design-system'

type TagPair = { key: string; value: string }

export default function WorkspacesPage() {
  const router = useRouter()
  const { selectedTeam, isLoading: isTeamScopeLoading } = useTeamScope()
  const [agentAPI] = useState(() => createAgentAPIProxyClientFromStorage())
  const [workspaces, setWorkspaces] = useState<Workspace[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [launchTarget, setLaunchTarget] = useState<Workspace | null>(null)
  const [launchInstruction, setLaunchInstruction] = useState('')
  const [launching, setLaunching] = useState(false)
  const [editTarget, setEditTarget] = useState<Workspace | null>(null)
  const [editName, setEditName] = useState('')
  const [editAllowPersonalUse, setEditAllowPersonalUse] = useState(false)
  const [editDescription, setEditDescription] = useState('')
  const [editTags, setEditTags] = useState<TagPair[]>([{ key: '', value: '' }])
  const [saving, setSaving] = useState(false)
  const [deletingId, setDeletingId] = useState<string | null>(null)

  const fetchWorkspaces = useCallback(async () => {
    if (isTeamScopeLoading) return
    setLoading(true)
    setError(null)
    try {
      const result = await agentAPI.listWorkspaces()
      setWorkspaces(result.workspaces.filter(workspace => selectedTeam
        ? workspace.scope === 'team' && workspace.team_id === selectedTeam
        : workspace.scope !== 'team' || workspace.allow_personal_use === true))
    } catch (err) {
      setError(err instanceof Error ? err.message : 'ワークスペースの取得に失敗しました')
    } finally {
      setLoading(false)
    }
  }, [agentAPI, isTeamScopeLoading, selectedTeam])

  useEffect(() => { void fetchWorkspaces() }, [fetchWorkspaces])

  const openEditor = (workspace: Workspace) => {
    setEditTarget(workspace)
    setEditName(workspace.name)
    setEditAllowPersonalUse(workspace.allow_personal_use === true)
    setEditDescription(workspace.description || '')
    setEditTags(workspace.tags && Object.keys(workspace.tags).length > 0
      ? Object.entries(workspace.tags).map(([key, value]) => ({ key, value }))
      : [{ key: '', value: '' }])
  }

  const updateEditTag = (index: number, field: keyof TagPair, value: string) => {
    setEditTags(items => items.map((item, itemIndex) => itemIndex === index ? { ...item, [field]: value } : item))
  }

  const removeEditTag = (index: number) => {
    setEditTags(items => items.length === 1 ? [{ key: '', value: '' }] : items.filter((_, itemIndex) => itemIndex !== index))
  }

  const workspaceTags = () => {
    const tags: Record<string, string> = {}
    for (const pair of editTags) {
      const key = pair.key.trim()
      const value = pair.value.trim()
      if (!key && !value) continue
      if (!key || !value) throw new Error('タグのキーと値を両方入力してください')
      if (Object.prototype.hasOwnProperty.call(tags, key)) throw new Error(`タグ「${key}」が重複しています`)
      tags[key] = value
    }
    return tags
  }

  const updateWorkspace = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!editTarget || !editName.trim()) return
    try {
      const tags = workspaceTags()
      setSaving(true)
      const updated = await agentAPI.updateWorkspace(editTarget.id, {
        name: editName.trim(),
        description: editDescription.trim(),
        tags,
        ...(editTarget.scope === 'team' && editAllowPersonalUse !== (editTarget.allow_personal_use === true)
          ? { allow_personal_use: editAllowPersonalUse }
          : {}),
      })
      setWorkspaces(items => items.map(item => item.id === updated.id ? updated : item))
      setEditTarget(null)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'ワークスペースの更新に失敗しました')
    } finally {
      setSaving(false)
    }
  }

  const deleteWorkspace = async (workspace: Workspace) => {
    if (!confirm(`「${workspace.name}」を削除しますか？保存されたファイルとコンテキストは復元できません。`)) return
    setDeletingId(workspace.id)
    setError(null)
    try {
      await agentAPI.deleteWorkspace(workspace.id)
      setWorkspaces(items => items.filter(item => item.id !== workspace.id))
    } catch (err) {
      setError(err instanceof Error ? err.message : 'ワークスペースの削除に失敗しました')
    } finally {
      setDeletingId(null)
    }
  }

  const launchWorkspace = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (!launchTarget) return
    setLaunching(true)
    setError(null)
    try {
      const message = launchInstruction.trim()
      const session = await agentAPI.start({
        workspace_id: launchTarget.id,
        params: message ? { message } : undefined,
        scope: selectedTeam ? 'team' : 'user',
        team_id: selectedTeam || undefined,
      })
      router.push(`/sessions/${session.session_id}`)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'ワークスペースからセッションを作成できませんでした')
      setLaunching(false)
    }
  }

  return (
    <main className="cc-page">
      <TopBar title="Workspaces" showSettingsButton>
        <div className="md:hidden"><NavigationTabs /></div>
      </TopBar>

      <ResourcePageLayout sidebar={<ResourceSidebar open={false} onClose={() => {}} navigation={<NavigationTabs />} title="Workspaces"><p className="text-sm leading-6 text-[var(--cc-color-text-muted)]">セッションのファイル、設定、会話コンテキストを保存し、必要なときに新しいセッションとして使用できます。</p></ResourceSidebar>}>
        <ResourcePageMain className="mx-auto max-w-5xl">
            {error && <Alert tone="danger" className="mb-5">{error}</Alert>}

            {loading ? (
              <div className="flex justify-center py-20"><LoaderCircle className="h-7 w-7 animate-spin text-[var(--cc-color-accent)]" aria-label="読み込み中" /></div>
            ) : workspaces.length === 0 ? (
              <EmptyState title="ワークスペースはまだありません" description="セッションの「…」メニューから「ワークスペースとして保存」を選ぶと、ここから再利用できます。" icon={<Archive />}>
                <Link href="/chats" className={actionClass('quiet', 'mt-3')}>セッションを見る</Link>
              </EmptyState>
            ) : (
              <ResourceList aria-label="保存済みワークスペース">
                {workspaces.map(workspace => (
                    <ResourceRow key={workspace.id} actions={<>
                      <button type="button" onClick={() => { setLaunchTarget(workspace); setLaunchInstruction('') }} className={actionClass('primary')}><Play className="h-4 w-4" />使用する</button>
                      {(workspace.scope !== 'team' || selectedTeam === workspace.team_id) && <>
                        <button type="button" onClick={() => openEditor(workspace)} className={actionClass('quiet')} aria-label={`${workspace.name}を編集`}><Pencil className="h-4 w-4" />編集</button>
                        <button type="button" onClick={() => void deleteWorkspace(workspace)} disabled={deletingId === workspace.id} className={actionClass('danger')} aria-label={`${workspace.name}を削除`}>{deletingId === workspace.id ? <LoaderCircle className="h-4 w-4 animate-spin" /> : <Trash2 className="h-4 w-4" />}削除</button>
                      </>}
                    </>}>
                      <div className="min-w-0">
                        <div className="flex items-center gap-3">
                          <Archive className="h-4 w-4 shrink-0 text-[var(--cc-color-accent)]" />
                          {!selectedTeam && workspace.scope === 'team' && workspace.team_id && <Tag>{workspace.team_id}</Tag>}
                          <h2 className="truncate font-semibold text-[var(--cc-color-text)]">{workspace.name}</h2>
                          <StatusPill tone={workspace.status === 'ready' ? 'success' : 'info'} progress={workspace.status !== 'ready'}>{workspace.status === 'ready' ? '利用可能' : '保存中'}</StatusPill>
                        </div>
                        {workspace.description && <p className="mt-2 text-sm text-[var(--cc-color-text-muted)]">{workspace.description}</p>}
                        {workspace.tags && Object.keys(workspace.tags).length > 0 && <div className="mt-2 flex flex-wrap gap-1.5" aria-label="ワークスペースタグ">
                          {Object.entries(workspace.tags).map(([key, value]) => <Tag key={key} className="font-mono">{key}={value}</Tag>)}
                        </div>}
                        <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-[var(--cc-color-text-muted)]">
                          <span className="inline-flex items-center gap-1"><Clock3 className="h-3.5 w-3.5" />保存 {formatDate(workspace.created_at)}</span>
                          <span>{workspace.use_count} 回使用</span>
                          {workspace.last_used_at && <span>最終使用 {formatDate(workspace.last_used_at)}</span>}
                        </div>
                      </div>
                    </ResourceRow>
                ))}
              </ResourceList>
            )}
        </ResourcePageMain>
      </ResourcePageLayout>

      {launchTarget && <div className="fixed inset-0 z-50 flex items-center justify-center bg-gray-950/50 px-4" onMouseDown={event => { if (event.target === event.currentTarget && !launching) setLaunchTarget(null) }}>
        <form onSubmit={launchWorkspace} className="w-full max-w-lg rounded-xl bg-white shadow-2xl dark:bg-gray-900" role="dialog" aria-modal="true" aria-labelledby="workspace-launch-title">
          <div className="flex items-start justify-between border-b border-gray-200 px-5 py-4 dark:border-gray-700"><div><p className="text-sm font-medium text-[var(--cc-color-accent)]">{launchTarget.name}</p><h2 id="workspace-launch-title" className="mt-0.5 text-lg font-semibold text-gray-950 dark:text-white">ワークスペースを使用する</h2></div><button type="button" disabled={launching} onClick={() => setLaunchTarget(null)} className="rounded p-1 text-gray-500 hover:bg-gray-100 dark:hover:bg-gray-800" aria-label="閉じる"><X className="h-5 w-5" /></button></div>
          <div className="px-5 py-5"><label className="block"><span className="text-sm font-medium text-gray-800 dark:text-gray-200">最初のメッセージ <span className="font-normal text-gray-500">（任意）</span></span><textarea autoFocus rows={5} value={launchInstruction} onChange={event => setLaunchInstruction(event.target.value)} placeholder="例: 前回の続きから、残っているテストを直してください" className="mt-2 w-full resize-y rounded-md border border-gray-300 bg-white px-3 py-2 text-gray-900 outline-none focus:border-teal-600 focus:ring-2 focus:ring-teal-100 dark:border-gray-600 dark:bg-gray-950 dark:text-white dark:focus:ring-teal-900" /><span className="mt-1.5 block text-xs text-gray-500">復元後、このメッセージを新しいセッションへ投稿します。</span></label></div>
          <div className="flex justify-end gap-2 border-t border-gray-200 bg-gray-50 px-5 py-3 dark:border-gray-700 dark:bg-gray-900"><button type="button" disabled={launching} onClick={() => setLaunchTarget(null)} className={actionClass('secondary')}>キャンセル</button><button type="submit" disabled={launching} className={actionClass('primary', 'min-w-36')}>{launching && <LoaderCircle className="h-4 w-4 animate-spin" />}{launching ? '復元中…' : 'セッションを作成'}</button></div>
        </form>
      </div>}

      {editTarget && <div className="fixed inset-0 z-50 flex items-center justify-center bg-gray-950/50 px-4" onMouseDown={event => { if (event.target === event.currentTarget && !saving) setEditTarget(null) }}>
        <form onSubmit={updateWorkspace} className="w-full max-w-lg rounded-xl bg-white shadow-2xl dark:bg-gray-900" role="dialog" aria-modal="true" aria-labelledby="workspace-edit-title">
          <div className="flex justify-between border-b border-gray-200 px-5 py-4 dark:border-gray-700"><h2 id="workspace-edit-title" className="text-lg font-semibold text-gray-950 dark:text-white">ワークスペースを編集</h2><button type="button" onClick={() => setEditTarget(null)} disabled={saving} className="rounded p-1 text-gray-500 hover:bg-gray-100 dark:hover:bg-gray-800" aria-label="閉じる"><X className="h-5 w-5" /></button></div>
          <div className="space-y-4 px-5 py-5">
            <label className="block"><span className="text-sm font-medium text-gray-800 dark:text-gray-200">名前</span><input autoFocus required maxLength={120} value={editName} onChange={event => setEditName(event.target.value)} className="mt-1.5 w-full rounded-md border border-gray-300 bg-white px-3 py-2 text-gray-900 dark:border-gray-600 dark:bg-gray-950 dark:text-white" /></label>
            <label className="block"><span className="text-sm font-medium text-gray-800 dark:text-gray-200">説明</span><textarea rows={3} maxLength={500} value={editDescription} onChange={event => setEditDescription(event.target.value)} className="mt-1.5 w-full resize-none rounded-md border border-gray-300 bg-white px-3 py-2 text-gray-900 dark:border-gray-600 dark:bg-gray-950 dark:text-white" /></label>
            {editTarget.scope === 'team' && <label className="flex items-start gap-2 text-sm text-gray-800 dark:text-gray-200">
              <input type="checkbox" checked={editAllowPersonalUse} onChange={event => setEditAllowPersonalUse(event.target.checked)} />
              チームメンバーが個人スコープで使用できるようにする
            </label>}
            <fieldset>
              <legend className="text-sm font-medium text-gray-800 dark:text-gray-200">タグ</legend>
              <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">SlackBot の workspace selector などで、完全一致する workspace を選ぶために使えます。</p>
              <div className="mt-2 space-y-2">
                {editTags.map((pair, index) => <div key={index} className="flex items-center gap-2">
                  <input aria-label={`タグ ${index + 1} のキー`} value={pair.key} onChange={event => updateEditTag(index, 'key', event.target.value)} placeholder="key" className="min-w-0 flex-1 rounded-md border border-gray-300 bg-white px-2.5 py-2 font-mono text-sm text-gray-900 dark:border-gray-600 dark:bg-gray-950 dark:text-white" />
                  <span className="text-sm text-gray-400">=</span>
                  <input aria-label={`タグ ${index + 1} の値`} value={pair.value} onChange={event => updateEditTag(index, 'value', event.target.value)} placeholder="value" className="min-w-0 flex-1 rounded-md border border-gray-300 bg-white px-2.5 py-2 font-mono text-sm text-gray-900 dark:border-gray-600 dark:bg-gray-950 dark:text-white" />
                  <button type="button" aria-label={`タグ ${index + 1} を削除`} onClick={() => removeEditTag(index)} className="rounded p-1.5 text-gray-400 hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-950/40">×</button>
                </div>)}
              </div>
              <button type="button" onClick={() => setEditTags(items => [...items, { key: '', value: '' }])} className={actionClass('quiet', 'mt-2')}>+ タグを追加</button>
            </fieldset>
          </div>
          <div className="flex justify-end gap-2 border-t border-gray-200 bg-gray-50 px-5 py-3 dark:border-gray-700 dark:bg-gray-900"><button type="button" onClick={() => setEditTarget(null)} disabled={saving} className={actionClass('secondary')}>キャンセル</button><button type="submit" disabled={saving || !editName.trim()} className={actionClass('primary')}>{saving && <LoaderCircle className="h-4 w-4 animate-spin" />}保存</button></div>
        </form>
      </div>}
    </main>
  )
}
