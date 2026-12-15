'use client'

import { SlackBotStatus } from '../../types/slackbot'
import NavigationTabs from './NavigationTabs'
import { FilterOption, ResourceSidebar, actionClass } from '@/design-system'

interface SlackbotFilterSidebarProps {
  statusFilter: SlackBotStatus | null
  onStatusFilterChange: (status: SlackBotStatus | null) => void
  isVisible?: boolean
  onToggleVisibility?: () => void
}

const statusOptions: { value: SlackBotStatus | null; label: string; description: string }[] = [
  { value: null, label: 'すべて', description: 'すべてのステータス' },
  { value: 'active', label: 'Active', description: '有効なSlackbot' },
  { value: 'paused', label: 'Paused', description: '一時停止中のSlackbot' },
]

export default function SlackbotFilterSidebar({
  statusFilter,
  onStatusFilterChange,
  isVisible = true,
  onToggleVisibility,
}: SlackbotFilterSidebarProps) {
  return (
    <ResourceSidebar open={isVisible} onClose={onToggleVisibility ?? (() => {})} navigation={<NavigationTabs />} title="フィルタ">
      <h3 className="mb-2 text-sm font-medium text-[var(--cc-color-text-muted)]">Status</h3>
      <div className="space-y-2">
        {statusOptions.map((option) => <FilterOption key={option.value ?? 'all-status'} selected={statusFilter === option.value} title={option.label} description={option.description} onClick={() => onStatusFilterChange(option.value)} />)}
      </div>
      {statusFilter !== null && <button type="button" onClick={() => onStatusFilterChange(null)} className={actionClass('quiet', 'mt-3 w-full')}>フィルタをクリア</button>}
    </ResourceSidebar>
  )
}
