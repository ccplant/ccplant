import { cleanup, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AddonShellPage from '../page'

const mocks = vi.hoisted(() => ({
  getAddonCatalog: vi.fn(),
  validateAddonManifest: vi.fn(),
}))

vi.mock('next/navigation', () => ({ useParams: () => ({ addon: 'repository-review' }) }))
vi.mock('../../../components/TopBar', () => ({
  default: ({ title, children }: { title?: string; children?: React.ReactNode }) => <header data-testid="top-bar"><span>{title}</span>{children}</header>,
}))
vi.mock('../../../components/NavigationTabs', () => ({ default: () => <nav aria-label="ccplant navigation" /> }))
vi.mock('@/lib/agentapi-proxy-client', () => ({ createCurrentDeploymentAgentAPIProxyClient: () => mocks }))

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
  mocks.validateAddonManifest.mockResolvedValue({ valid: true, revision: 'fixture' })
})

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
  vi.restoreAllMocks()
})

describe('AddonShellPage layout', () => {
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
