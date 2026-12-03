import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import SlackbotFormModal from '../SlackbotFormModal'

const mocks = vi.hoisted(() => ({
  begin: vi.fn(),
  verify: vi.fn(),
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
    beginSlackIdentityChallenge: mocks.begin,
    verifySlackIdentityChallenge: mocks.verify,
  }),
}))
vi.mock('../SessionProfileSelect', () => ({ default: () => null }))

beforeEach(() => {
  mocks.client.getUserInfo.mockResolvedValue({ principal_id: 'user-1' })
  mocks.client.getSettings.mockResolvedValue({ slack_user_id: 'U12345' })
  mocks.client.listSettingsSecrets.mockResolvedValue([])
  mocks.begin.mockResolvedValue({ workspace_id: 'T1', member_id: 'U12345', expires_in_seconds: 600 })
  mocks.verify.mockResolvedValue({
    slack_identity: {
      connection_id: 'managed', workspace_id: 'T1', member_id: 'U12345',
      assurance: 'dm_verified', verified_at: '2026-12-03T00:00:00Z',
    },
  })
})

afterEach(() => { cleanup(); vi.clearAllMocks() })

describe('SlackbotFormModal personal features', () => {
  it('requires and completes the DM challenge inside the bot form', async () => {
    render(<SlackbotFormModal isOpen onClose={vi.fn()} onSuccess={vi.fn()} />)

    const checkbox = screen.getByRole('checkbox', { name: /個人用Bot機能を利用する/ })
    fireEvent.click(checkbox)
    const send = await screen.findByRole('button', { name: 'DMで確認コードを送る' })
    fireEvent.click(send)
    await waitFor(() => expect(mocks.begin).toHaveBeenCalledWith('user-1', 'U12345'))

    fireEvent.change(screen.getByLabelText('Slack verification code'), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: '確認する' }))
    await waitFor(() => expect(mocks.verify).toHaveBeenCalledWith('user-1', '123456'))
    expect(await screen.findByText(/DM本人確認済み/)).toBeInTheDocument()
  })
})
