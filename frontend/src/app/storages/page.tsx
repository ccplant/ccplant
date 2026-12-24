'use client'

import TopBar from '../components/TopBar'
import NavigationTabs from '../components/NavigationTabs'
import { useTeamScope } from '../../contexts/TeamScopeContext'
import StorageManager from '../components/StorageManager'
import { ResourcePageActions, ResourcePageLayout, ResourcePageMain, ResourceSidebar } from '@/design-system'

export default function StoragesPage() {
  const { getScopeParams } = useTeamScope()
  return <main className="cc-page">
    <TopBar title="Storage" showSettingsButton><div className="md:hidden"><NavigationTabs /></div></TopBar>
    <ResourcePageLayout sidebar={<ResourceSidebar open={false} onClose={() => {}} navigation={<NavigationTabs />} title="Storage"><p className="text-sm leading-6 text-[var(--cc-color-text-muted)]">Session ProfileでStorageとマウント先を選ぶと、セッション間でファイルを共有できます。</p></ResourceSidebar>}>
      <ResourcePageMain>
        <StorageManager {...getScopeParams()} header={action => <ResourcePageActions>{action}</ResourcePageActions>} />
      </ResourcePageMain>
    </ResourcePageLayout>
  </main>
}
