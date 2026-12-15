'use client'

import { useState, useCallback, useEffect, useRef, Suspense } from 'react'

const CHATS_TAG_FILTERS_KEY = 'chats_tag_filters'
import Link from 'next/link'
import { Plus, RefreshCw } from 'lucide-react'
import { useSearchParams } from 'next/navigation'
import TagFilterSidebar from '../components/TagFilterSidebar'
import SessionListView from '../components/SessionListView'
import TopBar from '../components/TopBar'
import NavigationTabs from '../components/NavigationTabs'
import { ResourcePageActions, ResourcePageLayout, ResourcePageMain, actionClass } from '@/design-system'

interface TagFilter {
  [key: string]: string[]
}

function parseTagFiltersFromSearchParams(searchParams: URLSearchParams): TagFilter {
  const filters: TagFilter = {}
  searchParams.getAll('tag').forEach(tag => {
    const colonIdx = tag.indexOf(':')
    if (colonIdx > 0) {
      const key = tag.slice(0, colonIdx)
      const value = tag.slice(colonIdx + 1)
      if (key && value) {
        filters[key] = [...(filters[key] || []), value]
      }
    }
  })
  return filters
}

function ChatsPageInner() {
  const searchParams = useSearchParams()

  const [tagFilters, setTagFilters] = useState<TagFilter>(() => {
    const urlFilters = parseTagFiltersFromSearchParams(searchParams)
    if (Object.keys(urlFilters).length > 0) return urlFilters
    if (typeof window !== 'undefined') {
      try {
        const saved = localStorage.getItem(CHATS_TAG_FILTERS_KEY)
        if (saved) return JSON.parse(saved) as TagFilter
      } catch {
        // ignore parse error
      }
    }
    return {}
  })

  const isFirstRender = useRef(true)
  useEffect(() => {
    if (isFirstRender.current) {
      isFirstRender.current = false
      return
    }
    if (typeof window !== 'undefined') {
      if (Object.keys(tagFilters).length === 0) {
        localStorage.removeItem(CHATS_TAG_FILTERS_KEY)
      } else {
        localStorage.setItem(CHATS_TAG_FILTERS_KEY, JSON.stringify(tagFilters))
      }
    }
  }, [tagFilters])
  const [refreshKey, setRefreshKey] = useState(0)
  const [sidebarVisible, setSidebarVisible] = useState(false)

  const handleSessionsUpdate = useCallback(() => {
    setRefreshKey(prev => prev + 1)
  }, [])

  return (
    <main className="min-h-dvh bg-gray-50 dark:bg-gray-900">
      <TopBar
        title="Conversations"
        showFilterButton={true}
        showSettingsButton={true}
        onFilterToggle={() => setSidebarVisible(!sidebarVisible)}
      >
        {/* Mobile Navigation Tabs */}
        <div className="md:hidden">
          <NavigationTabs />
        </div>
      </TopBar>

      <ResourcePageLayout sidebar={<TagFilterSidebar
          onFiltersChange={setTagFilters}
          currentFilters={tagFilters}
          isVisible={sidebarVisible}
          onToggleVisibility={() => setSidebarVisible(!sidebarVisible)}
        />}>
        <ResourcePageMain>
          <ResourcePageActions>
            <button type="button" onClick={handleSessionsUpdate} className={actionClass('secondary')}><RefreshCw className="h-4 w-4" />更新</button>
            <Link href="/sessions/new" className={actionClass('primary')}><Plus className="h-4 w-4" />新しいセッション</Link>
          </ResourcePageActions>

          {/* アクティブフィルタの表示 */}
          {Object.keys(tagFilters).length > 0 && (
            <div className="mb-6 p-4 bg-blue-50 dark:bg-blue-900/20 border border-blue-200 dark:border-blue-800 rounded-lg">
              <div className="flex items-center justify-between">
                <div className="flex flex-wrap gap-2">
                  <span className="text-sm font-medium text-blue-800 dark:text-blue-200">
                    アクティブフィルタ:
                  </span>
                  {Object.entries(tagFilters).map(([key, values]) =>
                    values.map(value => (
                      <span
                        key={`${key}-${value}`}
                        className="inline-flex items-center px-2 py-1 text-xs bg-blue-100 dark:bg-blue-800 text-blue-800 dark:text-blue-200 rounded-full"
                      >
                        {key}: {value}
                        <button
                          onClick={() => {
                            const newFilters = { ...tagFilters }
                            newFilters[key] = newFilters[key].filter(v => v !== value)
                            if (newFilters[key].length === 0) {
                              delete newFilters[key]
                            }
                            setTagFilters(newFilters)
                          }}
                          className="ml-1 text-blue-600 dark:text-blue-300 hover:text-blue-800 dark:hover:text-blue-100"
                        >
                          ×
                        </button>
                      </span>
                    ))
                  )}
                </div>
                <button
                  onClick={() => setTagFilters({})}
                  className="text-sm text-blue-600 dark:text-blue-400 hover:text-blue-800 dark:hover:text-blue-300"
                >
                  すべてクリア
                </button>
              </div>
            </div>
          )}

          {/* セッション一覧 */}
          <SessionListView
            tagFilters={tagFilters}
            onSessionsUpdate={handleSessionsUpdate}
            key={refreshKey}
          />
        </ResourcePageMain>
      </ResourcePageLayout>
    </main>
  )
}

export default function ChatsPage() {
  return (
    <Suspense>
      <ChatsPageInner />
    </Suspense>
  )
}
