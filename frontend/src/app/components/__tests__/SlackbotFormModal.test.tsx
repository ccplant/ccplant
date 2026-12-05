import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import SlackbotFormModal from '../SlackbotFormModal'

const mocks = vi.hoisted(() => ({
  client: {
    getUserInfo: vi.fn(),
    getSettings: vi.fn(),
    listSettingsSecrets: vi.fn(),
  },
}))

vi.mock('../../../contexts/TeamScopeContext', () => ({
  useTeamScope: () => ({ selectedTeam: null, getScopeParams: () => ({ scope: 'user' }) }),
}))
vi.mock('../../../lib/agentapi-proxy-client', () => ({
  createAgentAPIProxyClientFromStorage: () => ({
    ...mocks.client,
  }),
}))
vi.mock('../SessionProfileSelect', () => ({ default: () => null }))

beforeEach(() => {
  mocks.client.getUserInfo.mockResolvedValue({ principal_id: 'user-1' })
  mocks.client.getSettings.mockResolvedValue({ slack_user_id: 'U12345' })
  mocks.client.listSettingsSecrets.mockResolvedValue([])
})

afterEach(() => { cleanup(); vi.clearAllMocks() })

describe('SlackbotFormModal personal features', () => {
  it('directs unverified owners to the home-channel settings without a member input', async () => {
    render(<SlackbotFormModal isOpen onClose={vi.fn()} onSuccess={vi.fn()} />)

    const checkbox = screen.getByRole('checkbox', { name: /個人用Bot機能を利用する/ })
    fireEvent.click(checkbox)

    const link = await screen.findByRole('link', { name: 'ホームチャンネル' })
    expect(link).toHaveAttribute('href', '/settings/personal/home-channel')
    expect(screen.queryByText('本人確認するSlack User ID')).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Slack verification code')).not.toBeInTheDocument()
  })

  it('shows the identity obtained from the completed DM challenge', async () => {
    mocks.client.getSettings.mockResolvedValue({
      slack_identity: {
        connection_id: 'managed', workspace_id: 'T1', member_id: 'U12345',
        assurance: 'dm_verified', verified_at: '2026-12-03T00:00:00Z',
      },
    })
    render(<SlackbotFormModal isOpen onClose={vi.fn()} onSuccess={vi.fn()} />)

    fireEvent.click(screen.getByRole('checkbox', { name: /個人用Bot機能を利用する/ }))

    expect(await screen.findByText(/DM本人確認済み: U12345/)).toBeInTheDocument()
  })
})
