'use client'

import { useState, useCallback, useEffect } from 'react'
import { SlackBot, SlackBotStatus } from '../../types/slackbot'
import SlackbotFilterSidebar from '../components/SlackbotFilterSidebar'
import SlackbotListView from '../components/SlackbotListView'
import SlackbotFormModal from '../components/SlackbotFormModal'
import TopBar from '../components/TopBar'
import NavigationTabs from '../components/NavigationTabs'
import { Plus, RefreshCw } from 'lucide-react'
import { ResourcePageActions, ResourcePageLayout, ResourcePageMain, actionClass } from '@/design-system'

const SLACKBOTS_STATUS_FILTER_KEY = 'slackbots_status_filter'

export default function SlackbotsPage() {
  const [statusFilter, setStatusFilter] = useState<SlackBotStatus | null>(() => {
    if (typeof window !== 'undefined') {
      const saved = localStorage.getItem(SLACKBOTS_STATUS_FILTER_KEY)
      if (saved === 'active' || saved === 'paused') return saved
    }
    return null
  })

  useEffect(() => {
    if (typeof window !== 'undefined') {
      if (statusFilter === null) {
        localStorage.removeItem(SLACKBOTS_STATUS_FILTER_KEY)
      } else {
        localStorage.setItem(SLACKBOTS_STATUS_FILTER_KEY, statusFilter)
      }
    }
  }, [statusFilter])

  const [sidebarVisible, setSidebarVisible] = useState(false)
  const [refreshKey, setRefreshKey] = useState(0)
  const [isFormModalOpen, setIsFormModalOpen] = useState(false)
  const [editingSlackbot, setEditingSlackbot] = useState<SlackBot | null>(null)

  const handleSlackbotsUpdate = useCallback(() => {
    setRefreshKey((prev) => prev + 1)
  }, [])

  const handleSlackbotEdit = useCallback((slackbot: SlackBot) => {
    setEditingSlackbot(slackbot)
    setIsFormModalOpen(true)
  }, [])

  const handleFormModalClose = useCallback(() => {
    setIsFormModalOpen(false)
    setEditingSlackbot(null)
  }, [])

  const handleFormModalSuccess = useCallback(() => {
    handleSlackbotsUpdate()
    handleFormModalClose()
  }, [handleSlackbotsUpdate, handleFormModalClose])

  const handleNewSlackbot = useCallback(() => {
    setEditingSlackbot(null)
    setIsFormModalOpen(true)
  }, [])

  return (
    <main className="min-h-dvh bg-gray-50 dark:bg-gray-900">
      <TopBar
        title="Slackbots"
        showFilterButton={true}
        showSettingsButton={true}
        onFilterToggle={() => setSidebarVisible(!sidebarVisible)}
      >
        {/* Mobile Navigation Tabs */}
        <div className="md:hidden">
          <NavigationTabs />
        </div>
      </TopBar>

      <ResourcePageLayout sidebar={<SlackbotFilterSidebar
          statusFilter={statusFilter}
          onStatusFilterChange={setStatusFilter}
          isVisible={sidebarVisible}
          onToggleVisibility={() => setSidebarVisible(!sidebarVisible)}
        />}>
        <ResourcePageMain>
          <ResourcePageActions>
            <button type="button" onClick={handleSlackbotsUpdate} className={actionClass('secondary')}><RefreshCw className="h-4 w-4" />更新</button>
            <button type="button" onClick={handleNewSlackbot} className={actionClass('primary')}><Plus className="h-4 w-4" />新しいSlackbot</button>
          </ResourcePageActions>

          {/* Active Filter Display */}
          {statusFilter && (
            <div className="mb-6 p-4 bg-blue-50 dark:bg-blue-900/20 border border-blue-200 dark:border-blue-800 rounded-lg">
              <div className="flex items-center justify-between">
                <div className="flex items-center gap-2 flex-wrap">
                  <span className="text-sm font-medium text-blue-800 dark:text-blue-200">
                    フィルタ:
                  </span>
                  <span className="inline-flex items-center px-2 py-1 text-xs bg-blue-100 dark:bg-blue-800 text-blue-800 dark:text-blue-200 rounded-full">
                    {statusFilter}
                    <button
                      onClick={() => setStatusFilter(null)}
                      className="ml-1 text-blue-600 dark:text-blue-300 hover:text-blue-800 dark:hover:text-blue-100"
                    >
                      ×
                    </button>
                  </span>
                </div>
                <button
                  onClick={() => setStatusFilter(null)}
                  className="text-sm text-blue-600 dark:text-blue-400 hover:text-blue-800 dark:hover:text-blue-300"
                >
                  クリア
                </button>
              </div>
            </div>
          )}

          {/* Slackbot List */}
          <SlackbotListView
            statusFilter={statusFilter}
            onSlackbotEdit={handleSlackbotEdit}
            onSlackbotsUpdate={handleSlackbotsUpdate}
            key={refreshKey}
          />
        </ResourcePageMain>
      </ResourcePageLayout>

      {/* Slackbot Form Modal */}
      <SlackbotFormModal
        isOpen={isFormModalOpen}
        onClose={handleFormModalClose}
        onSuccess={handleFormModalSuccess}
        editingSlackbot={editingSlackbot}
      />
    </main>
  )
}
