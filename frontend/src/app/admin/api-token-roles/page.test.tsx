// @vitest-environment happy-dom

import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'
import AdminApiTokenRolesPage from './page'

const client = vi.hoisted(() => ({
  getAdminApiTokenRoleCatalog: vi.fn(),
  saveAdminApiTokenRoleCatalog: vi.fn(),
}))

vi.mock('@/lib/agentapi-proxy-client', () => ({
  createCurrentDeploymentAgentAPIProxyClient: () => client,
}))

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

it('creates a role with an included role and an individual permission', async () => {
  const user = userEvent.setup()
  const viewer = { id: 'workspace-viewer', resource: 'workspace', resource_label: 'Workspace', label: 'Workspace 閲覧', permissions: ['workspace:read'] }
  const existing = { id: 'workspace-browse', label: '既存の閲覧ロール', permissions: [], roles: ['workspace-viewer'] }
  const created = { id: 'workspace-ops', label: 'Workspace 運用', permissions: ['workspace:update'], roles: ['workspace-browse'] }
  client.getAdminApiTokenRoleCatalog.mockResolvedValue({
    revision: '12', roles: [existing], built_in_roles: [viewer], permissions: ['workspace:update'],
  })
  client.saveAdminApiTokenRoleCatalog.mockResolvedValue({ revision: '13', roles: [existing, created] })

  render(<AdminApiTokenRolesPage />)
  await screen.findByText(existing.label)
  await user.click(screen.getByRole('button', { name: 'ロールを作成' }))
  await user.type(screen.getByLabelText('ロール ID'), created.id)
  await user.type(screen.getByLabelText('表示名'), created.label)
  await user.click(screen.getByRole('checkbox', { name: /既存の閲覧ロール/ }))
  await user.click(screen.getByRole('checkbox', { name: 'workspace:update' }))
  await user.click(screen.getByRole('button', { name: '保存' }))

  await screen.findByText(created.label)
  expect(client.saveAdminApiTokenRoleCatalog).toHaveBeenCalledWith({
    revision: '12', roles: [existing, created],
  })
})
