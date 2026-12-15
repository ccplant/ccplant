'use client'

import NavigationTabs from './NavigationTabs'
import { ResourceSidebar } from '@/design-system'

interface SessionProfileSidebarProps {
  isVisible?: boolean
  onToggleVisibility?: () => void
}

export default function SessionProfileSidebar({
  isVisible = true,
  onToggleVisibility,
}: SessionProfileSidebarProps) {
  return (
    <ResourceSidebar open={isVisible} onClose={onToggleVisibility ?? (() => {})} navigation={<NavigationTabs />} title="セッションプロファイル">
      <div className="space-y-3 text-sm leading-6 text-[var(--cc-color-text-muted)]">
        <p>セッション設定（環境変数、タグ、初期メッセージなど）を再利用可能なテンプレートとして保存できます。</p>
        <p>セッション作成時やWebhook・スケジュールの設定でプロファイルを選択して使用します。</p>
      </div>
    </ResourceSidebar>
  )
}
