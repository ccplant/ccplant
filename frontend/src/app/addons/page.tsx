'use client'

import { useEffect, useState } from 'react'
import Link from 'next/link'
import Image from 'next/image'
import { Boxes, ExternalLink, LoaderCircle, ShieldCheck } from 'lucide-react'
import NavigationTabs from '../components/NavigationTabs'
import TopBar from '../components/TopBar'
import { createCurrentDeploymentAgentAPIProxyClient } from '@/lib/agentapi-proxy-client'
import type { AddonCatalogEntry } from '@/types/addon'
import TeamAddonManager from './TeamAddonManager'

export default function AddonsPage() {
  const [addons, setAddons] = useState<AddonCatalogEntry[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)

  const loadCatalog = () => {
    return createCurrentDeploymentAgentAPIProxyClient().getAddonCatalog()
      .then((result) => setAddons(result.addons))
      .catch((reason) => setError(reason instanceof Error ? reason.message : 'Addon catalogを取得できませんでした'))
      .finally(() => setLoading(false))
  }

  useEffect(() => {
    void loadCatalog()
  }, [])

  return (
    <main className="min-h-dvh bg-slate-50 dark:bg-slate-950">
      <TopBar title="Addons" showSettingsButton><div className="md:hidden"><NavigationTabs /></div></TopBar>
      <div className="flex">
        <aside className="hidden w-64 shrink-0 border-r border-slate-200 bg-white p-4 md:block dark:border-slate-800 dark:bg-slate-900">
          <NavigationTabs />
          <p className="mt-4 px-1 text-xs leading-5 text-slate-500 dark:text-slate-400">この環境の管理者が承認した機能だけを表示します。</p>
        </aside>
        <section className="min-w-0 flex-1 px-4 py-8 md:px-8">
          <div className="mx-auto max-w-5xl">
            <div className="mb-8 max-w-2xl">
              <div className="flex items-center gap-3"><Boxes className="h-7 w-7 text-teal-700 dark:text-teal-300" /><h1 className="text-2xl font-semibold text-slate-950 dark:text-white">この環境の addon</h1></div>
              <p className="mt-3 text-sm leading-6 text-slate-600 dark:text-slate-300">Schedule、Webhook、Workspaceを組み合わせた、この環境専用の操作画面です。各addonは本体と分離して実行されます。</p>
            </div>
            {error && <div role="alert" className="border-l-4 border-red-600 bg-red-50 px-4 py-3 text-sm text-red-900 dark:bg-red-950/40 dark:text-red-100">{error}</div>}
			<TeamAddonManager onChanged={() => void loadCatalog()} />
            {loading ? <div className="flex py-20 justify-center"><LoaderCircle className="h-7 w-7 animate-spin text-teal-700" aria-label="読み込み中" /></div>
              : addons.length === 0 ? <div className="border-y border-slate-300 py-14 text-center dark:border-slate-700"><ShieldCheck className="mx-auto h-8 w-8 text-slate-400" /><h2 className="mt-4 font-medium text-slate-900 dark:text-white">利用できるaddonはありません</h2><p className="mt-2 text-sm text-slate-500">管理者が有効にすると、ここに表示されます。</p></div>
              : <div className="divide-y divide-slate-200 border-y border-slate-200 dark:divide-slate-800 dark:border-slate-800">{addons.map((addon) => (
                <article key={addon.name} className="grid gap-4 py-6 sm:grid-cols-[1fr_auto] sm:items-center">
                  <div className="min-w-0"><div className="flex items-center gap-3">{addon.icon_url ? <Image src={addon.icon_url} width={40} height={40} alt="" className="h-10 w-10 rounded-md" /> : <span className="flex h-10 w-10 items-center justify-center rounded-md bg-teal-950 text-white"><Boxes className="h-5 w-5" /></span>}<div><h2 className="font-semibold text-slate-950 dark:text-white">{addon.display_name}</h2><p className="text-xs text-slate-500">提供元: {addon.publisher || 'この環境の管理者'}</p></div></div>{addon.description && <p className="mt-3 max-w-2xl text-sm leading-6 text-slate-600 dark:text-slate-300">{addon.description}</p>}<div className="mt-3 flex flex-wrap gap-1.5">{addon.capabilities.map((capability) => <span key={capability} className="rounded-full border border-slate-300 px-2 py-0.5 text-xs text-slate-600 dark:border-slate-700 dark:text-slate-300">{capability}</span>)}</div></div>
                  <Link href={addon.entry_url} className="inline-flex items-center justify-center gap-2 rounded-md bg-teal-800 px-4 py-2 text-sm font-medium text-white hover:bg-teal-700 focus:outline-none focus:ring-2 focus:ring-teal-500 focus:ring-offset-2">開く<ExternalLink className="h-4 w-4" /></Link>
                </article>
              ))}</div>}
          </div>
        </section>
      </div>
    </main>
  )
}
