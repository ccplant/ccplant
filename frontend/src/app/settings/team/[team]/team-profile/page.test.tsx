import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import TeamProfilePage from './page'

const { deleteTeam, push, refresh } = vi.hoisted(() => ({
  deleteTeam: vi.fn(),
  push: vi.fn(),
  refresh: vi.fn(),
}))
const prompt = vi.fn()

vi.mock('next/navigation', () => ({ useRouter: () => ({ push, refresh }) }))
vi.mock('@/lib/agentapi-proxy-client', () => ({
  createAgentAPIProxyClientFromStorage: () => ({ deleteTeam }),
}))
vi.mock('../../../SettingsScopeContext', () => ({
  useSettingsScope: () => ({
    scopeId: 'team-id',
    userTeamNames: { 'team-id': '開発チーム' },
    setUserTeamName: vi.fn(),
  }),
}))

beforeEach(() => {
  vi.stubGlobal('window', Object.create(window, { prompt: { value: prompt } }))
})

afterEach(() => {
  vi.clearAllMocks()
  vi.unstubAllGlobals()
})

it.each([null, '開発チーム ', '編集中の名前'])('does not delete when confirmation is %s', (input) => {
  prompt.mockReturnValue(input)
  render(<TeamProfilePage />)
  fireEvent.change(screen.getByRole('textbox', { name: 'チーム名' }), { target: { value: '編集中の名前' } })
  fireEvent.click(screen.getByRole('button', { name: 'チームを削除' }))
  expect(deleteTeam).not.toHaveBeenCalled()
})

it('deletes the team after its saved name is entered', async () => {
  prompt.mockReturnValue('開発チーム')
  deleteTeam.mockResolvedValue(undefined)
  render(<TeamProfilePage />)
  fireEvent.click(screen.getByRole('button', { name: 'チームを削除' }))
  expect(prompt).toHaveBeenCalledWith(expect.stringContaining('開発チーム'))
  expect(deleteTeam).toHaveBeenCalledWith('team-id')
  await waitFor(() => expect(push).toHaveBeenCalledWith('/settings/personal/ai-providers'))
})
