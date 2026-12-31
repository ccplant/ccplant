'use client'

import { UsageFeaturesContext } from '@/app/usage/UsageFeaturesContext'
import { useContext, useEffect, useMemo, useState } from 'react'
import { Activity, RefreshCw, Timer, Zap } from 'lucide-react'
import { SettingsPageHeader } from '@/components/settings'
import { formatCompactNumber, formatDuration } from '../../usage/format'

type Range = '7d' | '30d' | '90d'
interface RuntimeBucket { start: string; sessions: number; runtime_seconds: number; running_seconds: number; suspended_seconds: number; peak_concurrent: number }
interface RuntimeDashboard {
  from: string; to: string; as_of: string; is_partial: boolean; timezone: string; coverage_started_at?: string
  summary: { runtime_seconds: number; running_seconds: number; suspended_seconds: number; sessions: number; peak_concurrent: number }
  trend: RuntimeBucket[]
}
interface UsageBreakdown { key: string; events: number; input_tokens: number; output_tokens: number; cached_input_tokens: number; cache_creation_tokens: number; reasoning_tokens: number }
interface TokenUsage extends Omit<UsageBreakdown, 'key'> { by_model: UsageBreakdown[] }

const ranges: Array<{ value: Range; label: string; days: number }> = [
  { value: '7d', label: '過去7日', days: 7 }, { value: '30d', label: '過去30日', days: 30 }, { value: '90d', label: '過去90日', days: 90 },
]
const totalTokens = (usage: Pick<UsageBreakdown, 'input_tokens' | 'output_tokens' | 'cached_input_tokens' | 'cache_creation_tokens'>) =>
  usage.input_tokens + usage.output_tokens + usage.cached_input_tokens + usage.cache_creation_tokens

export default function AdminUsagePage() {
  const features = useContext(UsageFeaturesContext)
  const [range, setRange] = useState<Range>('30d')
  const [runtime, setRuntime] = useState<RuntimeDashboard | null>(null)
  const [tokens, setTokens] = useState<TokenUsage | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [refreshedAt, setRefreshedAt] = useState(() => Date.now())
  const params = useMemo(() => {
    const days = ranges.find((item) => item.value === range)?.days ?? 30
    const to = new Date(refreshedAt)
    return new URLSearchParams({ from: new Date(to.getTime() - days * 86_400_000).toISOString(), to: to.toISOString(), timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC' })
  }, [range, refreshedAt])

  useEffect(() => {
    if (!features.model && !features.runtime) return
    let active = true
    const controller = new AbortController()
    setLoading(true); setError('')
    const read = async <T,>(url: string): Promise<T> => {
      const response = await fetch(url, { cache: 'no-store', signal: controller.signal })
      if (!response.ok) throw new Error('Usage 統計を取得できませんでした。')
      return response.json()
    }
    const tokenParams = new URLSearchParams(params)
    tokenParams.delete('timezone')
    void Promise.allSettled([
      features.runtime ? read<RuntimeDashboard>(`/api/v1/admin/session-usage/dashboard?${params}`) : null,
      features.model ? read<TokenUsage>(`/api/v1/admin/usage?${tokenParams}`) : null,
    ]).then(([daily, models]) => {
      if (!active) return
      setRuntime(daily.status === 'fulfilled' ? daily.value : null)
      setTokens(models.status === 'fulfilled' ? models.value : null)
      if (daily.status === 'rejected' || models.status === 'rejected') setError('Usage 統計を取得できませんでした。')
      setLoading(false)
    })
    return () => { active = false; controller.abort() }
  }, [params, features])

  if (!features.model && !features.runtime) return <p role="status">利用統計は無効です。</p>

  const maxDailySessions = runtime?.trend.reduce((max, bucket) => Math.max(max, bucket.sessions), 0) ?? 0
  const tokenTotal = tokens ? totalTokens(tokens) : 0
  const largestModel = tokens?.by_model.reduce((max, model) => Math.max(max, totalTokens(model)), 0) ?? 0

  return <>
    <SettingsPageHeader title="Usage 統計" description="システム全体の利用量を、所属やチームを区別せず集計します。" action={<div className="flex items-center gap-2">
      <select aria-label="集計期間" value={range} onChange={(event) => setRange(event.target.value as Range)} className="rounded-md border border-gray-300 bg-white px-3 py-2 text-sm text-gray-800 focus:border-blue-500 focus:outline-none focus:ring-1 focus:ring-blue-500 dark:border-gray-700 dark:bg-gray-900 dark:text-gray-100">{ranges.map((item) => <option key={item.value} value={item.value}>{item.label}</option>)}</select>
      <button type="button" aria-label="Usage 統計を更新" onClick={() => setRefreshedAt(Date.now())} disabled={loading} className="rounded-md border border-gray-300 p-2 text-gray-600 hover:bg-gray-100 disabled:opacity-50 dark:border-gray-700 dark:text-gray-300 dark:hover:bg-gray-800"><RefreshCw className={`h-4 w-4 ${loading ? 'animate-spin' : ''}`} /></button>
    </div>} />

    <div className="mb-5 border-l-4 border-blue-500 bg-blue-50 px-4 py-3 text-sm text-blue-900 dark:bg-blue-950/30 dark:text-blue-100">この画面と API は、チーム名・チーム ID・ユーザー・セッション・実行プール別の情報を返しません。</div>
    {error && <div role="alert" className="rounded-lg border border-red-200 bg-red-50 p-4 text-sm text-red-700 dark:border-red-900 dark:bg-red-950/30 dark:text-red-300">{error}</div>}
    {loading && !runtime && <div aria-label="Usage 統計を読み込み中" className="h-80 animate-pulse rounded-xl bg-gray-200 dark:bg-gray-800" />}
    {(runtime || tokens) && <div className={loading ? 'pointer-events-none space-y-7 opacity-50' : 'space-y-7'}>
      {runtime && <>
      <section className="overflow-hidden rounded-xl border border-gray-200 bg-white dark:border-gray-800 dark:bg-gray-900">
        <div className="border-b border-gray-200 p-6 dark:border-gray-800 md:p-8"><div className="flex items-center gap-2 text-sm font-medium text-gray-500 dark:text-gray-400"><Activity className="h-4 w-4 text-blue-600 dark:text-blue-400" />期間内に起動したセッション</div><div className="mt-4 text-5xl font-semibold tracking-tight tabular-nums text-gray-950 dark:text-white">{runtime.summary.sessions.toLocaleString()}</div></div>
        <div className="grid divide-y divide-gray-200 dark:divide-gray-800 sm:grid-cols-3 sm:divide-x sm:divide-y-0"><RuntimeMetric icon={<Timer className="h-4 w-4" />} label="総起動時間" value={formatDuration(runtime.summary.runtime_seconds)} /><RuntimeMetric icon={<Zap className="h-4 w-4" />} label="総動作時間" value={formatDuration(runtime.summary.running_seconds)} /><RuntimeMetric label="最大同時実行" value={runtime.summary.peak_concurrent.toLocaleString()} /></div>
      </section>

      <section><div className="mb-3 flex items-baseline justify-between"><h2 className="text-base font-semibold text-gray-900 dark:text-white">日別の起動数</h2>{runtime.is_partial && <span className="text-xs text-gray-500">{new Date(runtime.as_of).toLocaleString()} 時点</span>}</div><div className="divide-y divide-gray-200 border-y border-gray-200 dark:divide-gray-800 dark:border-gray-800">{runtime.trend.map((bucket) => <div key={bucket.start} className="grid grid-cols-[5rem_minmax(8rem,1fr)_auto] items-center gap-4 py-3 text-sm"><span className="text-gray-600 dark:text-gray-300">{new Date(bucket.start).toLocaleDateString('ja-JP', { month: 'numeric', day: 'numeric' })}</span><div className="h-2 overflow-hidden rounded-full bg-gray-200 dark:bg-gray-800"><div className="h-full rounded-full bg-blue-600 dark:bg-blue-400" style={{ width: `${maxDailySessions ? Math.max(2, bucket.sessions / maxDailySessions * 100) : 0}%` }} /></div><span className="tabular-nums text-gray-800 dark:text-gray-200">{bucket.sessions.toLocaleString()}</span></div>)}</div></section>

      </>}
      {tokens && <section><div className="mb-3 flex items-baseline justify-between"><h2 className="text-base font-semibold text-gray-900 dark:text-white">モデル利用量</h2><span className="text-sm font-medium tabular-nums text-gray-700 dark:text-gray-300">合計 {formatCompactNumber(tokenTotal)} tokens</span></div><div className="divide-y divide-gray-200 border-y border-gray-200 dark:divide-gray-800 dark:border-gray-800">{tokens.by_model.map((model) => { const total = totalTokens(model); return <div key={model.key || 'unknown'} className="grid gap-2 py-3 sm:grid-cols-[minmax(8rem,0.8fr)_minmax(12rem,1.2fr)_auto] sm:items-center sm:gap-5"><span className="truncate text-sm font-medium" title={model.key}>{model.key || 'Unknown model'}</span><div className="h-2 overflow-hidden rounded-full bg-gray-200 dark:bg-gray-800"><div className="h-full rounded-full bg-blue-600 dark:bg-blue-400" style={{ width: `${largestModel ? Math.max(2, total / largestModel * 100) : 0}%` }} /></div><span className="text-right text-sm tabular-nums">{formatCompactNumber(total)}</span></div> })}</div></section>}
    </div>}
  </>
}

function RuntimeMetric({ icon, label, value }: { icon?: React.ReactNode; label: string; value: string }) {
  return <div className="p-6 md:px-8"><div className="flex items-center gap-2 text-xs text-gray-500 dark:text-gray-400">{icon}{label}</div><div className="mt-2 text-xl font-semibold tabular-nums text-gray-950 dark:text-white">{value}</div></div>
}
