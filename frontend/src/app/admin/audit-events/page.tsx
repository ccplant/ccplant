'use client'

import { useEffect, useState } from 'react'
import { Alert, EmptyState, PageIntro, ResourceList, ResourceRow, StatusPill, Tag, actionClass } from '@/design-system'

interface AuditEvent {
  id: string
  kind: 'api' | 'executor'
  recorded_at: string
  actor_id?: string
  session_id?: string
  api?: { method: string; route: string; ip?: string; status: number }
  executor?: { directory: string; args?: string[] | null }
}

interface AuditPage {
  events: AuditEvent[]
  next_cursor?: string
}

const endpoint = '/api/v1/admin/audit-events'

export default function AuditEventsPage() {
  const [cursors, setCursors] = useState([''])
  const [refresh, setRefresh] = useState(0)
  const [page, setPage] = useState<AuditPage>()
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const cursor = cursors[cursors.length - 1]

  useEffect(() => {
    const controller = new AbortController()
    setLoading(true)
    setError('')
    setPage(undefined)
    const query = new URLSearchParams({ limit: '25' })
    if (cursor) query.set('cursor', cursor)
    void (async () => {
      // Strict Mode can discard a just-mounted effect before the request is needed.
      await Promise.resolve()
      if (controller.signal.aborted) return
      try {
        const response = await fetch(`${endpoint}?${query}`, { cache: 'no-store', signal: controller.signal })
        if (!response.ok) {
          if (response.status === 400 && cursor) throw new Error('ページの表示期限が切れました。先頭に戻ってください。')
          throw new Error('監査ログを取得できませんでした。')
        }
        const result = await response.json() as AuditPage
        if (!controller.signal.aborted) setPage(result)
      } catch (reason) {
        if (!controller.signal.aborted) setError(reason instanceof Error ? reason.message : '監査ログを取得できませんでした。')
      } finally {
        if (!controller.signal.aborted) setLoading(false)
      }
    })()
    return () => controller.abort()
  }, [cursor, refresh])

  function showLatest() {
    setCursors([''])
    setRefresh(value => value + 1)
  }

  return (
    <section className="cc-page">
      <div className="cc-page__content">
        <PageIntro title="監査ログ">
          <button type="button" className={actionClass()} onClick={showLatest} disabled={loading}>先頭に戻る</button>
        </PageIntro>
        <RetentionSettings />
        {loading && <p role="status">監査ログを読み込み中です。</p>}
        {error && <Alert tone="danger">{error}</Alert>}
        {page && page.events.length > 0 && (
          <ResourceList aria-label="監査ログ一覧">
            {page.events.map(event => <AuditRow key={`${event.session_id ?? "api"}:${event.id}`} event={event} />)}
          </ResourceList>
        )}
        {page && page.events.length === 0 && !page.next_cursor && <EmptyState title="このページに監査ログはありません" />}
        <nav aria-label="監査ログのページ" className="mt-4 flex flex-wrap gap-2">
          <button type="button" className={actionClass()} disabled={loading || cursors.length < 2} onClick={() => setCursors(stack => stack.slice(0, -1))}>前へ</button>
          <button type="button" className={actionClass()} disabled={loading || !page?.next_cursor} onClick={() => {
            const next = page?.next_cursor
            if (next) setCursors(stack => [...stack, next])
          }}>次へ</button>
        </nav>
      </div>
    </section>
  )
}

function AuditRow({ event }: { event: AuditEvent }) {
  const [expanded, setExpanded] = useState(false)
  const { api } = event
  return (
    <ResourceRow actions={event.kind === 'executor' && event.session_id && (
      <button type="button" className={actionClass('quiet')} aria-expanded={expanded} onClick={() => setExpanded(value => !value)}>
        {expanded ? '詳細を閉じる' : '実行詳細'}
      </button>
    )}>
      <div className="flex flex-wrap items-center gap-2">
        <Tag>{api ? 'API' : 'Bash'}</Tag>
        <time dateTime={event.recorded_at}>{new Date(event.recorded_at).toLocaleString('ja-JP')}</time>
        {api && <StatusPill tone={api.status >= 500 ? 'danger' : api.status >= 400 ? 'warning' : 'neutral'}>HTTP {api.status}</StatusPill>}
      </div>
      <p className="break-all font-mono text-sm">{api ? `${api.method} ${api.route || '（ルート未確定）'}` : event.executor?.directory || '実行場所は非公開'}</p>
      <dl className="flex flex-wrap gap-x-4 gap-y-1 break-all text-sm">
        {event.actor_id && <div><dt className="inline">ユーザー </dt><dd className="inline">{event.actor_id}</dd></div>}
        {api?.ip && <div><dt className="inline">IP </dt><dd className="inline font-mono">{api.ip}</dd></div>}
        {event.session_id && <div><dt className="inline">セッション </dt><dd className="inline font-mono">{event.session_id}</dd></div>}
      </dl>
      {expanded && event.session_id && <ExecutorDetails sessionID={event.session_id} eventID={event.id} />}
    </ResourceRow>
  )
}

function ExecutorDetails({ sessionID, eventID }: { sessionID: string; eventID: string }) {
  const [args, setArgs] = useState<string[] | null>()
  const [failed, setFailed] = useState(false)

  useEffect(() => {
    const controller = new AbortController()
    void (async () => {
      // Strict Mode can discard a just-mounted effect before the request is needed.
      await Promise.resolve()
      if (controller.signal.aborted) return
      try {
        const response = await fetch(`${endpoint}/executor/${encodeURIComponent(sessionID)}/${encodeURIComponent(eventID)}`, {
          cache: 'no-store', signal: controller.signal,
        })
        if (!response.ok) throw new Error()
        const event = await response.json() as AuditEvent
        if (!controller.signal.aborted) setArgs(event.executor?.args ?? null)
      } catch {
        if (!controller.signal.aborted) setFailed(true)
      }
    })()
    return () => controller.abort()
  }, [sessionID, eventID])

  if (failed) return <Alert tone="danger">実行詳細を取得できませんでした。</Alert>
  if (args === null) return <p>実行引数の表示には機微情報の参照権限が必要です。</p>
  if (!args) return <p role="status">実行詳細を読み込み中です。</p>
  return <pre aria-label="実行引数" className="mt-2 max-h-64 overflow-auto whitespace-pre-wrap break-all text-sm">{JSON.stringify(args, null, 2)}</pre>
}

function RetentionSettings() {
  const [policy, setPolicy] = useState<{ days: number; version: string }>()
  const [days, setDays] = useState('')
  const [saving, setSaving] = useState(false)
  const [message, setMessage] = useState('')
  const [revision, setRevision] = useState(0)

  useEffect(() => {
    const controller = new AbortController()
    setPolicy(undefined)
    void fetch(`${endpoint}/retention`, { cache: 'no-store', signal: controller.signal })
      .then(async response => {
        if (response.status === 403) return
        if (!response.ok) throw new Error()
        const result = await response.json()
        if (controller.signal.aborted || !Number.isInteger(result.days) || !result.version) return
        setPolicy(result)
        setDays(String(result.days))
      })
      .catch(() => {
        if (!controller.signal.aborted) setMessage('保持設定を取得できませんでした。')
      })
    return () => controller.abort()
  }, [revision])

  async function save() {
    if (!policy || saving || !days) return
    if (Number(days) > 0 && (policy.days === 0 || Number(days) < policy.days) &&
        !window.confirm('保持期間を過ぎた監査ログは順次削除され、復元できません。変更しますか？')) return
    setSaving(true)
    setMessage('')
    try {
      const response = await fetch(`${endpoint}/retention`, {
        method: 'PUT', cache: 'no-store', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ days: Number(days), version: policy.version }),
      })
      if (response.status === 409) {
        setMessage('別の管理者が更新したため最新の設定を読み直しました。')
        setRevision(value => value + 1)
        return
      }
      if (response.status === 403) {
        setMessage('保持設定を変更する権限がありません。')
        return
      }
      if (!response.ok) throw new Error()
      const saved = await response.json()
      setPolicy(saved)
      setDays(String(saved.days))
      setMessage('保持期間を保存しました。')
    } catch {
      setMessage('保持期間を保存できませんでした。')
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="mb-4">
      {policy && (
        <form className="flex flex-wrap items-center gap-3" onSubmit={event => { event.preventDefault(); void save() }}>
          <label>監査ログの保持日数
            <input type="number" className="ml-2 w-24 rounded border bg-transparent p-2" required min={0} max={3650}
              disabled={saving} value={days} onChange={event => setDays(event.target.value)} />
          </label>
          <span className="text-sm">0 は無期限。期限を過ぎたログは毎時削除されます。</span>
          <button type="submit" className={actionClass()} disabled={saving || !days || Number(days) === policy.days}>保持期間を保存</button>
        </form>
      )}
      {message && <p role="status">{message}</p>}
    </div>
  )
}
