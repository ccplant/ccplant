'use client'

import { WebhookStatus, WebhookType } from '../../types/webhook'
import NavigationTabs from './NavigationTabs'
import { FilterOption, ResourceSidebar, actionClass } from '@/design-system'

interface WebhookFilterSidebarProps {
  statusFilter: WebhookStatus | null
  onStatusFilterChange: (status: WebhookStatus | null) => void
  typeFilter: WebhookType | null
  onTypeFilterChange: (type: WebhookType | null) => void
  isVisible?: boolean
  onToggleVisibility?: () => void
}

const statusOptions: { value: WebhookStatus | null; label: string; description: string }[] = [
  { value: null, label: 'すべて', description: 'すべてのステータス' },
  { value: 'active', label: 'Active', description: '有効なWebhook' },
  { value: 'paused', label: 'Paused', description: '一時停止中のWebhook' },
]

const typeOptions: { value: WebhookType | null; label: string; description: string }[] = [
  { value: null, label: 'すべて', description: 'すべてのタイプ' },
  { value: 'github', label: 'GitHub', description: 'GitHub Webhooks' },
  { value: 'custom', label: 'Custom', description: 'カスタムWebhooks' },
]

export default function WebhookFilterSidebar({
  statusFilter,
  onStatusFilterChange,
  typeFilter,
  onTypeFilterChange,
  isVisible = true,
  onToggleVisibility,
}: WebhookFilterSidebarProps) {
  const hasFilter = statusFilter !== null || typeFilter !== null

  return (
    <ResourceSidebar open={isVisible} onClose={onToggleVisibility ?? (() => {})} navigation={<NavigationTabs />} title="フィルタ">
      <section className="mb-6" aria-labelledby="webhook-status-filter">
        <h3 id="webhook-status-filter" className="mb-2 text-sm font-medium text-[var(--cc-color-text-muted)]">Status</h3>
        <div className="space-y-2">
          {statusOptions.map((option) => <FilterOption key={option.value ?? 'all-status'} selected={statusFilter === option.value} title={option.label} description={option.description} onClick={() => onStatusFilterChange(option.value)} />)}
        </div>
      </section>
      <section aria-labelledby="webhook-type-filter">
        <h3 id="webhook-type-filter" className="mb-2 text-sm font-medium text-[var(--cc-color-text-muted)]">Type</h3>
        <div className="space-y-2">
          {typeOptions.map((option) => <FilterOption key={option.value ?? 'all-type'} selected={typeFilter === option.value} title={option.label} description={option.description} onClick={() => onTypeFilterChange(option.value)} />)}
        </div>
      </section>
      {hasFilter && <button type="button" onClick={() => { onStatusFilterChange(null); onTypeFilterChange(null) }} className={actionClass('quiet', 'mt-3 w-full')}>フィルタをクリア</button>}
    </ResourceSidebar>
  )
}
