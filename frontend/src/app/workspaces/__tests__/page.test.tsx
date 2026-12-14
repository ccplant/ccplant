import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import WorkspacesPage from '../page'

const mocks = vi.hoisted(() => ({
  listWorkspaces: vi.fn(),
  updateWorkspace: vi.fn(),
  push: vi.fn(),
}))

vi.mock('next/navigation', () => ({ useRouter: () => ({ push: mocks.push }) }))
vi.mock('../../components/TopBar', () => ({ default: ({ children }: { children?: React.ReactNode }) => <>{children}</> }))
vi.mock('../../components/NavigationTabs', () => ({ default: () => null }))
vi.mock('../../../contexts/TeamScopeContext', () => ({
  useTeamScope: () => ({ selectedTeam: null, isLoading: false }),
}))
vi.mock('../../../lib/agentapi-proxy-client', () => ({
  createAgentAPIProxyClientFromStorage: () => ({
    listWorkspaces: mocks.listWorkspaces,
    updateWorkspace: mocks.updateWorkspace,
  }),
}))

const workspace = {
  id: 'workspace-one', source_session_id: 'session-one', snapshot_id: 'snapshot-one',
  name: 'Slack base', owner_user_id: 'alice', scope: 'user' as const, status: 'ready' as const,
  created_at: '2026-12-01T00:00:00Z', use_count: 0, tags: { purpose: 'slackbot' },
}

beforeEach(() => {
  mocks.listWorkspaces.mockResolvedValue({ workspaces: [workspace] })
  mocks.updateWorkspace.mockResolvedValue({ ...workspace, tags: { purpose: 'slackbot', environment: 'production' } })
})

afterEach(() => { cleanup(); vi.clearAllMocks() })

describe('WorkspacesPage tags', () => {
  it('shows workspace tags and saves arbitrary tags from the editor', async () => {
    const { container } = render(<WorkspacesPage />)

    expect(await screen.findByText('purpose=slackbot')).toBeInTheDocument()
    expect(container.querySelector('.cc-resource-list[aria-label="保存済みワークスペース"]')).toBeInTheDocument()
    expect(container.querySelector('.cc-resource-row')).toBeInTheDocument()
    expect(screen.getByText('利用可能')).toHaveClass('cc-status')
    expect(screen.getByRole('button', { name: '使用する' })).toHaveClass('cc-action--primary')
    fireEvent.click(screen.getByRole('button', { name: 'Slack baseを編集' }))
    expect(screen.getByLabelText('タグ 1 のキー')).toHaveValue('purpose')
    expect(screen.getByLabelText('タグ 1 の値')).toHaveValue('slackbot')

    fireEvent.click(screen.getByRole('button', { name: '+ タグを追加' }))
    fireEvent.change(screen.getByLabelText('タグ 2 のキー'), { target: { value: 'environment' } })
    fireEvent.change(screen.getByLabelText('タグ 2 の値'), { target: { value: 'production' } })
    fireEvent.click(screen.getByRole('button', { name: '保存' }))

    await waitFor(() => expect(mocks.updateWorkspace).toHaveBeenCalledWith('workspace-one', {
      name: 'Slack base',
      description: '',
      tags: { purpose: 'slackbot', environment: 'production' },
    }))
    expect(await screen.findByText('environment=production')).toBeInTheDocument()
  })
})
