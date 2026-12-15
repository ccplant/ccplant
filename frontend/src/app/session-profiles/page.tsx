'use client'

import { useState, useCallback } from 'react'
import { SessionProfile } from '../../types/session_profile'
import SessionProfileListView from '../components/SessionProfileListView'
import { useRouter } from 'next/navigation'
import { useTeamScope } from '../../contexts/TeamScopeContext'
import SessionProfileSidebar from '../components/SessionProfileSidebar'
import TopBar from '../components/TopBar'
import NavigationTabs from '../components/NavigationTabs'
import { Plus, RefreshCw } from 'lucide-react'
import { ResourcePageActions, ResourcePageLayout, ResourcePageMain, actionClass } from '@/design-system'

export default function SessionProfilesPage() {
  const [refreshKey, setRefreshKey] = useState(0)
  const router = useRouter()
  const { getScopeParams } = useTeamScope()
  const [sidebarVisible, setSidebarVisible] = useState(false)

  const handleProfilesUpdate = useCallback(() => {
    setRefreshKey((prev) => prev + 1)
  }, [])

  const handleProfileEdit = (profile: SessionProfile) => router.push(`/session-profiles/${encodeURIComponent(profile.id)}`)
  const handleNewProfile = () => {
    const scope = getScopeParams()
    const query = new URLSearchParams({ scope: scope.scope, ...(scope.team_id ? { team_id: scope.team_id } : {}) })
    router.push(`/session-profiles/new?${query}`)
  }

  return (
    <main className="min-h-dvh bg-gray-50 dark:bg-gray-900">
      <TopBar
        title="Profiles"
        showFilterButton={true}
        showSettingsButton={true}
        onFilterToggle={() => setSidebarVisible((prev) => !prev)}
      >
        {/* Mobile Navigation Tabs */}
        <div className="md:hidden">
          <NavigationTabs />
        </div>
      </TopBar>

      <ResourcePageLayout sidebar={<SessionProfileSidebar
          isVisible={sidebarVisible}
          onToggleVisibility={() => setSidebarVisible((prev) => !prev)}
        />}>
        <ResourcePageMain>
          <ResourcePageActions>
            <button type="button" onClick={handleProfilesUpdate} className={actionClass('secondary')}><RefreshCw className="h-4 w-4" />更新</button>
            <button type="button" onClick={handleNewProfile} className={actionClass('primary')}><Plus className="h-4 w-4" />新しいプロファイル</button>
          </ResourcePageActions>

          {/* Session Profile List */}
          <SessionProfileListView
            onProfileEdit={handleProfileEdit}
            onProfilesUpdate={handleProfilesUpdate}
            key={refreshKey}
          />
        </ResourcePageMain>
      </ResourcePageLayout>

    </main>
  )
}
