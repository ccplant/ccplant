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
import { Alert, EmptyState, PageIntro, ResourceList, ResourceRow, Tag, actionClass } from '@/design-system'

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
    <main className="cc-page">
      <TopBar title="Addons" showSettingsButton><div className="md:hidden"><NavigationTabs /></div></TopBar>
      <div className="flex">
        <aside className="hidden w-64 shrink-0 border-r border-slate-200 bg-white p-4 md:block dark:border-slate-800 dark:bg-slate-900">
          <NavigationTabs />
          <p className="mt-4 px-1 text-xs leading-5 text-slate-500 dark:text-slate-400">この環境の管理者が承認した機能だけを表示します。</p>
        </aside>
        <section className="min-w-0 flex-1">
          <div className="cc-page__content max-w-5xl">
            <PageIntro title={<span className="flex items-center gap-3"><Boxes className="h-6 w-6 text-[var(--cc-color-accent)]" />この環境の addon</span>} description="Schedule、Webhook、Workspaceを組み合わせた、この環境専用の操作画面です。各addonは本体と分離して実行されます。" />
            {error && <Alert tone="danger">{error}</Alert>}
			<TeamAddonManager onChanged={() => void loadCatalog()} />
            {loading ? <div className="flex py-20 justify-center"><LoaderCircle className="h-7 w-7 animate-spin text-[var(--cc-color-accent)]" aria-label="読み込み中" /></div>
              : addons.length === 0 ? <EmptyState title="利用できるaddonはありません" description="管理者が有効にすると、ここに表示されます。"><ShieldCheck className="mx-auto mb-4 h-8 w-8 text-slate-400" /></EmptyState>
              : <ResourceList aria-label="利用可能なaddon">{addons.map((addon) => (
                <ResourceRow key={addon.name} actions={<Link href={addon.entry_url} className={actionClass('primary')}>開く<ExternalLink className="h-4 w-4" /></Link>}>
                  <div className="min-w-0"><div className="flex items-center gap-3">{addon.icon_url ? <Image src={addon.icon_url} width={40} height={40} alt="" className="h-10 w-10 rounded-md" /> : <span className="flex h-10 w-10 items-center justify-center rounded-md bg-[var(--cc-color-accent)] text-white"><Boxes className="h-5 w-5" /></span>}<div><h2 className="font-semibold text-slate-950 dark:text-white">{addon.display_name}</h2><p className="text-xs text-slate-500">提供元: {addon.publisher || 'この環境の管理者'}</p></div></div>{addon.description && <p className="mt-3 max-w-2xl text-sm leading-6 text-slate-600 dark:text-slate-300">{addon.description}</p>}<div className="mt-3 flex flex-wrap gap-1.5">{addon.capabilities.map((capability) => <Tag key={capability}>{capability}</Tag>)}</div></div>
                </ResourceRow>
              ))}</ResourceList>}
          </div>
        </section>
      </div>
    </main>
  )
}
