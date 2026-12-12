import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import SandboxDomainsButton from '../SandboxDomainsButton'
import type { AgentAPIProxyClient } from '../../../lib/agentapi-proxy-client'

afterEach(() => cleanup())

describe('SandboxDomainsButton', () => {
  it('explains count mode while showing observed verdicts', async () => {
    const client = {
      getSessionSandboxDomains: vi.fn().mockResolvedValue({
        allowed: ['allowed.example'],
        denied: ['observed.example'],
        sandbox: { enabled: true, count_mode: true },
      }),
      getSandboxPolicies: vi.fn().mockResolvedValue({ sandbox_policies: [] }),
    } as unknown as AgentAPIProxyClient

    render(<SandboxDomainsButton sessionId="session-1" agentAPI={client} />)
    fireEvent.click(screen.getByTitle('サンドボックス アクセスドメイン'))

    expect(await screen.findByText(/カウントモードです/)).toBeVisible()
    expect(screen.getByRole('button', { name: '拒否判定（通信は許可） (1)' })).toBeVisible()
    expect(screen.getByText('observed.example')).toBeVisible()
    await waitFor(() => expect(client.getSessionSandboxDomains).toHaveBeenCalledWith('session-1'))
  })
})
