'use client'

import { ScheduleStatus } from '../../types/schedule'
import NavigationTabs from './NavigationTabs'
import { FilterOption, ResourceSidebar, actionClass } from '@/design-system'

interface ScheduleFilterSidebarProps {
  statusFilter: ScheduleStatus | null
  onStatusFilterChange: (status: ScheduleStatus | null) => void
  isVisible?: boolean
  onToggleVisibility?: () => void
}

const statusOptions: { value: ScheduleStatus | null; label: string; description: string }[] = [
  { value: null, label: 'すべて', description: 'すべてのスケジュールを表示' },
  { value: 'active', label: 'Active', description: '有効なスケジュール' },
  { value: 'paused', label: 'Paused', description: '一時停止中のスケジュール' },
  { value: 'completed', label: 'Completed', description: '完了したスケジュール' },
]

export default function ScheduleFilterSidebar({
  statusFilter,
  onStatusFilterChange,
  isVisible = true,
  onToggleVisibility,
}: ScheduleFilterSidebarProps) {
  return (
    <ResourceSidebar open={isVisible} onClose={onToggleVisibility ?? (() => {})} navigation={<NavigationTabs />} title="Status">
      <div className="space-y-2">
        {statusOptions.map((option) => <FilterOption key={option.value ?? 'all'} selected={statusFilter === option.value} title={option.label} description={option.description} onClick={() => onStatusFilterChange(option.value)} />)}
      </div>
      {statusFilter !== null && <button type="button" onClick={() => onStatusFilterChange(null)} className={actionClass('quiet', 'mt-3 w-full')}>フィルタをクリア</button>}
    </ResourceSidebar>
  )
}
