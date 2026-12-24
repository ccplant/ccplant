import type { Chat } from '../../types/chat'
import type { Session, SessionStatus } from '../../types/agentapi'
import { StatusPill, type StatusTone } from '@/design-system'

interface StatusBadgeProps {
  status: Chat['status'] | Session['status'] | SessionStatus
  variant?: 'green' | 'yellow' | 'red' | 'gray'
  className?: string
}

const statusConfig: Record<string, { label: string; tone: StatusTone; progress?: boolean }> = {
  running: { label: 'Running', tone: 'warning', progress: true },
  completed: { label: 'Completed', tone: 'success' },
  failed: { label: 'Failed', tone: 'danger' },
  pending: { label: 'Pending', tone: 'neutral' },
  cancelled: { label: 'Cancelled', tone: 'neutral' },
  creating: { label: '作成中', tone: 'info', progress: true },
  starting: { label: '起動中', tone: 'info', progress: true },
  active: { label: 'Active', tone: 'success' },
  suspended: { label: 'Suspended', tone: 'neutral' },
  suspending: { label: 'サスペンド中', tone: 'info', progress: true },
  resuming: { label: '再開中', tone: 'info', progress: true },
  restoring: { label: '再開中', tone: 'info', progress: true },
  unhealthy: { label: 'Unhealthy', tone: 'danger' },
  terminating: { label: '削除中', tone: 'neutral', progress: true },
  terminated: { label: '削除済み', tone: 'neutral' },
  stopped: { label: 'Stopped', tone: 'neutral' },
  error: { label: 'Error', tone: 'danger' },
  timeout: { label: 'Timeout', tone: 'warning' },
  unknown: { label: 'Unknown', tone: 'neutral' },
}

export default function StatusBadge({ status, className = '' }: StatusBadgeProps) {
  const config = statusConfig[status] || statusConfig.unknown
  return <StatusPill tone={config.tone} progress={config.progress} className={className}>{config.label}</StatusPill>
}
