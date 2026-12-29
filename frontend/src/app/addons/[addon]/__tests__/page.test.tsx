import { cleanup, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AddonShellPage from '../page'

const mocks = vi.hoisted(() => ({
  getAddonCatalog: vi.fn(),
  validateAddonManifest: vi.fn(),
  replace: vi.fn(),
  getSchedule: vi.fn(),
  getUserInfo: vi.fn(),
  getSessionAccess: vi.fn(),
  getConfig: vi.fn(),
}))

vi.mock('next/navigation', () => ({ useParams: () => ({ addon: 'repository-review' }), useRouter: () => mocks }))
vi.mock('../../../components/TopBar', () => ({
  default: ({ title, children }: { title?: string; children?: React.ReactNode }) => <header data-testid="top-bar"><span>{title}</span>{children}</header>,
}))
vi.mock('../../../components/NavigationTabs', () => ({ default: () => <nav aria-label="ccplant navigation" /> }))
vi.mock('@/lib/agentapi-proxy-client', () => ({
  createCurrentDeploymentAgentAPIProxyClient: () => mocks,
  getAgentAPIProxyConfigFromStorage: mocks.getConfig,
}))

const addon = {
  name: 'repository-review',
  revision: 'fixture',
  display_name: 'Repository review',
  description: 'Review repositories',
  publisher: 'ccplant',
  icon_url: '',
  ui_origin: 'https://repository-review.addons.example.test',
  entry_url: '/addons/repository-review',
  capabilities: [],
  scope: 'operator' as const,
}

beforeEach(() => {
  vi.spyOn(console, 'error').mockImplementation(() => undefined)
  const happyDOM = (window as Window & { happyDOM?: { settings: { disableIframePageLoading: boolean } } }).happyDOM
  if (happyDOM) happyDOM.settings.disableIframePageLoading = true
  mocks.getAddonCatalog.mockResolvedValue({ addons: [addon] })
  mocks.getConfig.mockReturnValue({ baseURL: '/api/v1' })
  mocks.validateAddonManifest.mockResolvedValue({ valid: true, revision: 'fixture' })
})

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
  vi.restoreAllMocks()
})

describe('AddonShellPage layout', () => {
  it('blocks chat setup when native sessions would be opened through a different deployment', async () => {
    mocks.getAddonCatalog.mockResolvedValue({ addons: [{ ...addon, capabilities: ['schedules.read', 'schedules.openchat'] }] })
    mocks.getConfig.mockReturnValue({ baseURL: 'https://other.example/api/v1' })
    render(<AddonShellPage />)
    await screen.findByText(/標準プロキシ/)
    expect(screen.queryByTitle('Repository review')).not.toBeInTheDocument()
    expect(mocks.replace).not.toHaveBeenCalled()
  })

  it('replaces the addon with the native chat only for requests from the approved frame', async () => {
    mocks.getAddonCatalog.mockResolvedValue({ addons: [{ ...addon, capabilities: ['schedules.read', 'schedules.openchat'] }] })
    mocks.getSchedule.mockResolvedValue({
      id: 's1', scope: 'user', user_id: 'me', labels: { 'ccplant.io/addon': addon.name },
      session_config: { reuse_session: true }, last_execution: { status: 'success', session_id: 'my-chat' },
    })
    mocks.getUserInfo.mockResolvedValue({ principal_id: 'me' })
    mocks.getSessionAccess.mockResolvedValue({ mode: 'direct' })
    render(<AddonShellPage />)
    const frame = await screen.findByTitle('Repository review') as HTMLIFrameElement
    const request = {
      source: frame.contentWindow, origin: addon.ui_origin,
      data: { version: 1, addon: addon.name, request_id: 'open', action: 'schedules.openchat', payload: { id: 's1' } },
    }
    window.dispatchEvent(new MessageEvent('message', { ...request, origin: 'https://other.example' }))
    window.dispatchEvent(new MessageEvent('message', { ...request, source: window }))
    expect(mocks.getSchedule).not.toHaveBeenCalled()
    window.dispatchEvent(new MessageEvent('message', request))
    window.dispatchEvent(new MessageEvent('message', request))
    await waitFor(() => expect(mocks.replace).toHaveBeenCalledWith('/sessions/my-chat'))
    expect(mocks.replace).toHaveBeenCalledOnce()
  })

  it('rejects a registration replaced after listing', async () => {
    mocks.validateAddonManifest.mockResolvedValue({ valid: true, revision: 'replacement' })
    render(<AddonShellPage />)
    await screen.findByText(/登録が変更されました/)
    expect(screen.queryByTitle('Repository review')).not.toBeInTheDocument()
  })

  it('keeps the ccplant top bar and responsive navigation around the addon frame', async () => {
    render(<AddonShellPage />)

    expect(screen.getByTestId('top-bar')).toBeInTheDocument()
    expect(screen.getAllByRole('navigation', { name: 'ccplant navigation' })).toHaveLength(2)

    const frame = await screen.findByTitle('Repository review')
    expect(frame).toHaveAttribute('src', 'https://repository-review.addons.example.test/')
    expect(frame).toHaveClass('h-full')
    expect(frame).not.toHaveClass('min-h-dvh')
    expect(screen.getByTestId('top-bar')).toHaveTextContent('Repository review')
  })

  it('keeps navigation visible when the addon cannot be opened', async () => {
    mocks.getAddonCatalog.mockResolvedValue({ addons: [] })
    render(<AddonShellPage />)

    expect(await screen.findByText('Addonを開けません')).toBeInTheDocument()
    expect(screen.getByTestId('top-bar')).toBeInTheDocument()
    expect(screen.getAllByRole('navigation', { name: 'ccplant navigation' })).toHaveLength(2)
    await waitFor(() => expect(mocks.validateAddonManifest).not.toHaveBeenCalled())
  })
})
