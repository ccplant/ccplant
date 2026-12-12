'use client'

import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import Link from 'next/link'
import { ArrowLeft, Copy, LoaderCircle, ShieldCheck, TriangleAlert, X } from 'lucide-react'
import { useParams } from 'next/navigation'
import { AddonBrokerError, AddonCapabilityBroker, isAddonRequestMessage } from '@/lib/addon-broker'
import { createCurrentDeploymentAgentAPIProxyClient } from '@/lib/agentapi-proxy-client'
import type { AddonCatalogEntry, AddonResponseMessage } from '@/types/addon'

type GeneratedSecret = { type: 'webhook'; id: string; name: string; secret: string }

export default function AddonShellPage() {
  const params = useParams<{ addon: string }>()
  const addonName = params.addon
  const iframeRef = useRef<HTMLIFrameElement>(null)
  const responses = useRef(new Map<string, Promise<AddonResponseMessage>>())
  const [addon, setAddon] = useState<AddonCatalogEntry | null>(null)
  const [loading, setLoading] = useState(true)
  const [frameLoaded, setFrameLoaded] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [generatedSecret, setGeneratedSecret] = useState<GeneratedSecret | null>(null)
  const api = useMemo(() => createCurrentDeploymentAgentAPIProxyClient(), [])

  useEffect(() => {
    api.getAddonCatalog().then(async (catalog) => {
      const found = catalog.addons.find((item) => item.name === addonName)
      if (!found) throw new Error('このaddonは無効か、利用権限がありません')
      if (new URL(found.ui_origin).origin === window.location.origin) throw new Error('Addonはccplantと別originで配信する必要があります')
	  await api.validateAddonManifest(found.name)
      setAddon(found)
    }).catch((reason) => setError(reason instanceof Error ? reason.message : 'Addonを読み込めませんでした')).finally(() => setLoading(false))
  }, [addonName, api])

  const broker = useMemo(() => addon ? new AddonCapabilityBroker({
    addon,
    api,
    confirm: (message) => window.confirm(message),
    onGeneratedSecret: setGeneratedSecret,
  }) : null, [addon, api])

  useEffect(() => {
    if (!addon || !broker) return
    const listener = (event: MessageEvent) => {
      if (event.source !== iframeRef.current?.contentWindow || event.origin !== addon.ui_origin || !isAddonRequestMessage(event.data) || event.data.addon !== addon.name) return
      let response = responses.current.get(event.data.request_id)
      if (!response) {
        response = broker.request(event.data).then((result): AddonResponseMessage => ({ version: 1, addon: addon.name, request_id: event.data.request_id, ok: true, result })).catch((reason): AddonResponseMessage => ({
          version: 1, addon: addon.name, request_id: event.data.request_id, ok: false,
          error: { code: reason instanceof AddonBrokerError ? reason.code : 'request_failed', message: reason instanceof Error ? reason.message : 'Request failed' },
        }))
        if (responses.current.size >= 256) {
          const oldest = responses.current.keys().next().value
          if (oldest) responses.current.delete(oldest)
        }
        responses.current.set(event.data.request_id, response)
      }
      void response.then((value) => iframeRef.current?.contentWindow?.postMessage(value, addon.ui_origin))
    }
    window.addEventListener('message', listener)
    return () => window.removeEventListener('message', listener)
  }, [addon, broker])

  const notifyReady = useCallback(() => {
    setFrameLoaded(true)
    if (!addon) return
    iframeRef.current?.contentWindow?.postMessage({ version: 1, type: 'ccplant.addon.ready', addon: addon.name, capabilities: addon.capabilities, tag_policy: addon.tag_policy, scope: addon.scope, team_id: addon.team_id }, addon.ui_origin)
  }, [addon])

  if (loading) return <main className="grid min-h-dvh place-items-center bg-slate-950 text-white"><LoaderCircle className="h-7 w-7 animate-spin" aria-label="読み込み中" /></main>
  if (error || !addon) return <main className="grid min-h-dvh place-items-center bg-slate-950 px-6 text-white"><div className="max-w-md text-center"><TriangleAlert className="mx-auto h-9 w-9 text-amber-300" /><h1 className="mt-4 text-xl font-semibold">Addonを開けません</h1><p className="mt-2 text-sm text-slate-300">{error}</p><Link href="/addons" className="mt-6 inline-flex items-center gap-2 rounded-md bg-white px-4 py-2 text-sm font-medium text-slate-950"><ArrowLeft className="h-4 w-4" />一覧へ戻る</Link></div></main>

  return (
    <main className="flex min-h-dvh flex-col bg-slate-950">
      <header className="flex min-h-16 flex-wrap items-center gap-x-5 gap-y-2 border-b border-teal-700/50 bg-[#062b31] px-4 py-3 text-white md:px-6">
        <Link href="/addons" className="rounded p-1 text-teal-100 hover:bg-white/10" aria-label="Addon一覧へ戻る"><ArrowLeft className="h-5 w-5" /></Link>
        <div className="min-w-0 flex-1"><div className="flex items-center gap-2"><ShieldCheck className="h-4 w-4 text-teal-300" /><h1 className="truncate font-semibold">{addon.display_name}</h1></div><p className="truncate text-xs text-teal-100/70">分離実行中 · 提供元 {addon.publisher || 'この環境の管理者'} · {addon.ui_origin}</p></div>
        <details className="relative"><summary className="cursor-pointer list-none rounded-md border border-teal-500/50 px-3 py-1.5 text-xs text-teal-50 hover:bg-white/10">許可 {addon.capabilities.length}件</summary><div className="absolute right-0 z-20 mt-2 w-64 border border-slate-700 bg-slate-900 p-3 shadow-xl"><p className="text-xs leading-5 text-slate-300">このaddonは次の操作だけを要求できます。</p><ul className="mt-2 space-y-1">{addon.capabilities.map((item) => <li key={item} className="text-xs text-teal-200">{item}</li>)}</ul></div></details>
      </header>
      <div className="relative min-h-0 flex-1 bg-white">
        {!frameLoaded && <div className="absolute inset-0 z-10 grid place-items-center bg-slate-100"><div className="text-center"><LoaderCircle className="mx-auto h-7 w-7 animate-spin text-teal-800" /><p className="mt-3 text-sm text-slate-600">Addonを読み込んでいます</p></div></div>}
        <iframe ref={iframeRef} src={`${addon.ui_origin}/`} title={addon.display_name} sandbox="allow-scripts allow-same-origin" referrerPolicy="no-referrer" allow="" onLoad={notifyReady} className="h-full min-h-[calc(100dvh-4rem)] w-full border-0" />
      </div>
      {generatedSecret && <div className="fixed inset-0 z-50 grid place-items-center bg-slate-950/70 px-4"><section role="dialog" aria-modal="true" aria-labelledby="generated-secret-title" className="w-full max-w-lg rounded-lg bg-white p-6 shadow-2xl"><div className="flex items-start justify-between gap-4"><div><p className="text-xs font-medium text-teal-800">ccplant trusted UI</p><h2 id="generated-secret-title" className="mt-1 text-lg font-semibold text-slate-950">Webhook secretを保存してください</h2></div><button onClick={() => setGeneratedSecret(null)} className="rounded p-1 text-slate-500 hover:bg-slate-100" aria-label="閉じる"><X className="h-5 w-5" /></button></div><p className="mt-3 text-sm leading-6 text-slate-600">{generatedSecret.name} のsecretはaddonには渡されません。この画面を閉じると再表示できません。</p><div className="mt-4 flex items-center gap-2 rounded-md bg-slate-950 p-3 text-white"><code className="min-w-0 flex-1 break-all text-sm">{generatedSecret.secret}</code><button onClick={() => void navigator.clipboard.writeText(generatedSecret.secret)} className="rounded p-2 hover:bg-white/10" aria-label="secretをコピー"><Copy className="h-4 w-4" /></button></div><button onClick={() => setGeneratedSecret(null)} className="mt-5 w-full rounded-md bg-teal-800 px-4 py-2 text-sm font-medium text-white hover:bg-teal-700">保存しました</button></section></div>}
    </main>
  )
}
