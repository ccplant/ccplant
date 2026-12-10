import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import NavigationTabs from '../NavigationTabs'

const mocks = vi.hoisted(() => ({
  getAddonCatalog: vi.fn(),
  pathname: '/chats',
}))

vi.mock('next/navigation', () => ({
  usePathname: () => mocks.pathname,
}))

vi.mock('@/lib/agentapi-proxy-client', () => ({
  createCurrentDeploymentAgentAPIProxyClient: () => mocks,
}))

beforeEach(() => {
  mocks.pathname = '/chats'
  mocks.getAddonCatalog.mockResolvedValue({
    addons: [
      { name: 'xxx', display_name: 'xxx', entry_url: '/addons/xxx' },
      { name: 'yyy', display_name: 'yyy', entry_url: '/addons/yyy' },
      { name: 'zzz', display_name: 'zzz', entry_url: '/addons/zzz' },
    ],
  })
})

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe('NavigationTabs addon group', () => {
  it('lists catalog addons after a dedicated separator', async () => {
    render(<NavigationTabs />)

    await waitFor(() => expect(mocks.getAddonCatalog).toHaveBeenCalledOnce())
    fireEvent.click(screen.getByRole('button', { name: /Sessions/ }))

    const separator = screen.getByRole('separator', { name: 'addons' })
    expect(separator).toHaveTextContent('--- addons ---')
    const menu = separator.parentElement as HTMLElement
    const links = within(menu).getAllByRole('link')
    expect(links.slice(-3).map((link) => link.textContent)).toEqual(['xxx', 'yyy', 'zzz'])
    expect(links.slice(-3).map((link) => link.getAttribute('href'))).toEqual([
      '/addons/xxx',
      '/addons/yyy',
      '/addons/zzz',
    ])
  })

  it('uses the matching addon as the selected resource', async () => {
    mocks.pathname = '/addons/yyy'
    render(<NavigationTabs />)

    expect(await screen.findByRole('button', { name: /yyy/ })).toBeInTheDocument()
  })
})
