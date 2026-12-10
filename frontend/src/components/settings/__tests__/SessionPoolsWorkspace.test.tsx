/**
 * @vitest-environment happy-dom
 */
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { SessionPoolsWorkspace } from '../SessionPoolsWorkspace'

describe('SessionPoolsWorkspace team scope', () => {
  const client = {
    listClusterSessionManagers: vi.fn(),
    listSessionPools: vi.fn(),
    getSessionPoolStatus: vi.fn(),
    listSessionPoolBindings: vi.fn(),
    listManagedSessionPoolSuppliers: vi.fn(),
    createClusterSessionManager: vi.fn(),
    createSessionPool: vi.fn(),
  }

  beforeEach(() => {
    vi.clearAllMocks()
    client.listClusterSessionManagers.mockResolvedValue([
      { id: 'team-manager', name: 'Team Manager', scope: 'team', owner_id: 'org/platform', enabled: true },
      { id: 'other-manager', name: 'Other Manager', scope: 'team', owner_id: 'org/security', enabled: true },
      { id: 'system-manager', name: 'System Manager', scope: 'system', enabled: true },
    ])
    client.listSessionPools.mockResolvedValue([
      { name: 'team-pool', enabled: true },
      { name: 'other-pool', enabled: true },
    ])
    client.getSessionPoolStatus.mockResolvedValue({ session_pools: [], session_managers: [] })
    client.listSessionPoolBindings.mockImplementation(async (pool: string) => pool === 'team-pool'
      ? [{ id: 'team-binding', pool, subject_type: 'team', subject_id: 'org/platform', role: 'manage_and_use', enabled: true }]
      : [{ id: 'other-binding', pool, subject_type: 'team', subject_id: 'org/security', role: 'manage_and_use', enabled: true }])
    client.listManagedSessionPoolSuppliers.mockResolvedValue([])
    client.createClusterSessionManager.mockResolvedValue({
      manager: { id: 'new-manager', name: 'New Team Manager', scope: 'team', owner_id: 'org/platform', enabled: false },
      registration_token: 'one-time-token',
      expires_at: '2026-12-10T12:00:00Z',
    })
    client.createSessionPool.mockResolvedValue({ name: 'new-team-pool', enabled: true })
  })

  it('shows only resources managed by the selected team', async () => {
    render(<SessionPoolsWorkspace scope="team" scopeId="org/platform" client={client as never} />)

    expect((await screen.findAllByText('Team Manager')).length).toBeGreaterThan(0)
    expect(screen.getAllByText('team-pool').length).toBeGreaterThan(0)
    expect(screen.queryByText('Other Manager')).not.toBeInTheDocument()
    expect(screen.queryByText('System Manager')).not.toBeInTheDocument()
    expect(screen.queryByText('other-pool')).not.toBeInTheDocument()
  })

  it('creates managers and pools with team ownership', async () => {
    render(<SessionPoolsWorkspace scope="team" scopeId="org/platform" client={client as never} />)
    await screen.findAllByText('Team Manager')

    fireEvent.change(screen.getByPlaceholderText('Tokyo Kubernetes'), { target: { value: 'New Team Manager' } })
    fireEvent.click(screen.getByRole('button', { name: 'Manager を登録' }))
    await waitFor(() => expect(client.createClusterSessionManager).toHaveBeenCalledWith('New Team Manager', 'team', 'org/platform'))

    fireEvent.change(screen.getByPlaceholderText('linux-standard'), { target: { value: 'new-team-pool' } })
    fireEvent.click(screen.getByRole('button', { name: 'Logical Pool を作成' }))
    await waitFor(() => expect(client.createSessionPool).toHaveBeenCalledWith({ name: 'new-team-pool', team_id: 'org/platform' }))
  })
})
