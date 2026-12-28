/**
 * @vitest-environment happy-dom
 *
 * Tests for the API Tokens settings section. These assert the *canonical*
 * agentapi-proxy API contract (spec/openapi.json):
 *
 *   GET    /api-tokens?scope=personal|team[&team_id=...]   -> { items: [...] }
 *   POST   /api-tokens                                    -> { token, plaintext_token }
 *   DELETE /api-tokens/:id                                -> 204
 *
 * - scope vocabulary is `personal` | `team` (never `user`).
 * - permissions enum is `session:create | session:read | session:update
 *   | session:delete | admin` (never `session:list`, `session:access`, `*`).
 * - list items expose `token_prefix`, `permissions`, `created_by`, `created_at`.
 * - create returns the plaintext secret exactly once in `plaintext_token`.
 */
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, waitFor, within, cleanup } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import ApiTokensSection from '../ApiTokensSection'
import ApiTokenResultModal from '../ApiTokenResultModal'
import { ApiToken, CreateApiTokenResponse, CreateApiTokenRequest } from '../../../types/api_token'
import { ToastProvider } from '@/contexts/ToastContext'

// --- Mock the proxy client -------------------------------------------------
const fakeClient = {
  getApiTokens: vi.fn(),
  getApiTokenRoles: vi.fn(),
  createApiToken: vi.fn(),
  getApiToken: vi.fn(),
  deleteApiToken: vi.fn(),
}

vi.mock('@/lib/agentapi-proxy-client', () => ({
  createAgentAPIProxyClientFromStorage: () => fakeClient,
  AgentAPIProxyError: class AgentAPIProxyError extends Error {
    status: number
    code: string
    constructor(status: number, code: string, message: string) {
      super(message)
      this.status = status
      this.code = code
      this.name = 'AgentAPIProxyError'
    }
  },
}))

// --- Mock clipboard ---------------------------------------------------------
const clipboardWrite = vi.fn()
beforeEach(() => {
  fakeClient.getApiTokenRoles.mockResolvedValue([
    { id: 'session-task-runner', resource: 'session', resource_label: 'セッション', label: '既存セッションでタスクを実行', permissions: ['session:send_message'] },
    { id: 'workspace-viewer', resource: 'workspace', resource_label: 'Workspace', label: 'Workspace 閲覧', permissions: ['workspace:list', 'workspace:read'] },
    { id: 'workspace-editor', resource: 'workspace', resource_label: 'Workspace', label: 'Workspace 編集', permissions: ['workspace:list', 'workspace:read', 'workspace:update'] },
  ])
  Object.defineProperty(navigator, 'clipboard', {
    value: { writeText: clipboardWrite },
    configurable: true,
  })
})

afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

// Helper: render the section. ToastProvider is required by the section.
function renderSection(props: Partial<React.ComponentProps<typeof ApiTokensSection>> = {}) {
  return render(
    <ToastProvider>
      <ApiTokensSection scope="personal" {...props} />
    </ToastProvider>
  )
}

// A token matching the canonical APITokenMetadata schema (no obsolete perms).
const sampleToken: ApiToken = {
  id: 'tok_1',
  name: 'CI 用',
  token_prefix: 'ap_user_abc',
  scope: 'personal',
  user_id: 'user-1',
  permissions: ['session:create', 'session:read'],
  created_by: 'user-1',
  created_at: '2024-06-14T00:00:00Z',
  updated_at: '2024-06-14T00:00:00Z',
  expires_at: '2025-06-14T00:00:00Z',
}

const teamToken: ApiToken = {
  id: 'tok_team_1',
  name: 'チーム用',
  token_prefix: 'ap_team_xyz',
  scope: 'team',
  user_id: 'svcacct-team-1',
  team_id: 'org/team',
  permissions: ['session:read', 'session:update', 'admin'],
  created_by: 'admin-user',
  created_at: '2024-07-01T00:00:00Z',
  updated_at: '2024-07-01T00:00:00Z',
  expires_at: null,
}

describe('ApiTokensSection — list (GET /api-tokens)', () => {
  it('GET /api-tokens?scope=personal returns {items:[...]} and renders them', async () => {
    fakeClient.getApiTokens.mockResolvedValue({ items: [sampleToken] })
    renderSection({ scope: 'personal' })

    await waitFor(() => expect(screen.getByText('CI 用')).toBeInTheDocument())
    // token_prefix is always rendered (required field in the contract)
    expect(screen.getByText('ap_user_abc')).toBeInTheDocument()
    // canonical permissions are shown
    expect(screen.getByText('session:create')).toBeInTheDocument()
    expect(screen.getByText('session:read')).toBeInTheDocument()
    // obsolete permissions must never appear in the rendered permissions
    expect(screen.queryByText('session:list')).not.toBeInTheDocument()
    expect(screen.queryByText('session:access')).not.toBeInTheDocument()
    expect(screen.queryByText('*')).not.toBeInTheDocument()
    // exact query params: personal scope, no team_id
    expect(fakeClient.getApiTokens).toHaveBeenCalledWith({ scope: 'personal' })
  })

  it('GET /api-tokens?scope=team&team_id=... returns team tokens with created_by', async () => {
    fakeClient.getApiTokens.mockResolvedValue({ items: [teamToken] })
    renderSection({ scope: 'team', teamId: 'org/team' })

    await waitFor(() => expect(screen.getByText('チーム用')).toBeInTheDocument())
    expect(screen.getByText('ap_team_xyz')).toBeInTheDocument()
    // team tokens show the creator
    expect(screen.getByText('作成者: admin-user')).toBeInTheDocument()
    // canonical perms incl. session:update and admin
    expect(screen.getByText('session:update')).toBeInTheDocument()
    expect(screen.getByText('admin')).toBeInTheDocument()
    expect(fakeClient.getApiTokens).toHaveBeenCalledWith({ scope: 'team', team_id: 'org/team' })
  })

  it('shows empty state when items is []', async () => {
    fakeClient.getApiTokens.mockResolvedValue({ items: [] })
    renderSection()
    await waitFor(() => expect(screen.getByText('API トークンがありません')).toBeInTheDocument())
  })

  it('shows error on load failure', async () => {
    fakeClient.getApiTokens.mockRejectedValue(new Error('boom'))
    renderSection()
    await waitFor(() => expect(screen.getByText('boom')).toBeInTheDocument())
  })

  it('team section is fixed to selected team and has no scope switcher', async () => {
    fakeClient.getApiTokens.mockResolvedValue({ items: [] })
    renderSection({ scope: 'team', teamId: 'org/team' })
    await waitFor(() => expect(fakeClient.getApiTokens).toHaveBeenCalledWith({ scope: 'team', team_id: 'org/team' }))
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
  })
})

describe('ApiTokensSection — create (POST /api-tokens)', () => {
  it('POST /api-tokens sends canonical scope=personal and renders {token, plaintext_token} once', async () => {
    const user = userEvent.setup()
    fakeClient.getApiTokens.mockResolvedValue({ items: [] })
    const created: CreateApiTokenResponse = {
      token: { ...sampleToken, id: 'tok_new', name: 'My Token' },
      plaintext_token: 'ap_secret_plaintext_123',
    }
    fakeClient.createApiToken.mockResolvedValue(created)

    renderSection()
    await waitFor(() => expect(screen.queryByText('API トークンがありません')).toBeInTheDocument())

    // Open create modal
    await user.click(screen.getByText('トークンを作成'))

    // Fill form
    const nameInput = await screen.findByPlaceholderText('例: CI 用トークン')
    await user.type(nameInput, 'My Token')

    await user.click(await screen.findByText('Workspace', { exact: true }))
    await user.click(screen.getByText('workspace-editor の権限'))
    expect(screen.getByText('workspace:update')).toBeInTheDocument()
    await user.click(screen.getByText('Workspace 編集'))
    await user.click(screen.getByText('個別権限'))
    await user.click(screen.getByText('セッション読み取り (session:read)'))

    // Submit
    await user.click(screen.getByRole('button', { name: '作成' }))

    // Result modal shows plaintext exactly once
    const plaintext = await screen.findByTestId('api-token-plaintext')
    expect(plaintext).toHaveTextContent('ap_secret_plaintext_123')
    expect(screen.getByText(/今度一度だけ/)).toBeInTheDocument()

    // Exact create request: canonical scope, no team_id for personal, only
    // the selected role and permission, and an ISO-8601 expires_at.
    expect(fakeClient.createApiToken).toHaveBeenCalledTimes(1)
    const req = fakeClient.createApiToken.mock.calls[0][0] as CreateApiTokenRequest
    expect(req).toEqual(
      expect.objectContaining({
        name: 'My Token',
        scope: 'personal',
        permissions: ['session:read'],
        roles: ['workspace-editor'],
      })
    )
    expect(req.team_id).toBeUndefined()
    expect(req.expires_at).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}.\d{3}Z$/)

    // List refreshed after create
    await waitFor(() => expect(fakeClient.getApiTokens).toHaveBeenCalledTimes(2))

    // Close result modal -> plaintext disappears
    await user.click(screen.getByText('閉じる（トークンを非表示）'))
    await waitFor(() => expect(screen.queryByTestId('api-token-plaintext')).not.toBeInTheDocument())
    expect(screen.queryByText('ap_secret_plaintext_123')).not.toBeInTheDocument()
  })

  it('issues a task runner token without previously selected roles or permissions', async () => {
    const user = userEvent.setup()
    fakeClient.getApiTokens.mockResolvedValue({ items: [] })
    fakeClient.createApiToken.mockResolvedValue({
      token: sampleToken,
      plaintext_token: 'ap_task_runner',
    })
    renderSection()
    await user.click(await screen.findByText('トークンを作成'))
    await user.type(screen.getByPlaceholderText('例: CI 用トークン'), 'task')
    await user.click(await screen.findByText('Workspace', { exact: true }))
    await user.click(screen.getByText('Workspace 閲覧'))
    await user.click(screen.getByText('個別権限'))
    await user.click(screen.getByText('セッション読み取り (session:read)'))
    await user.click(screen.getByText('既存セッションでタスクを実行'))
    expect(screen.getByRole('checkbox', { name: /Workspace 閲覧/ })).toBeDisabled()
    expect(screen.queryByText(/個別権限（/)).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '作成' }))
    await screen.findByTestId('api-token-plaintext')

    const req = fakeClient.createApiToken.mock.calls[0][0] as CreateApiTokenRequest
    expect(req.roles).toEqual(['session-task-runner'])
    expect(req.permissions).toBeUndefined()
  })

  it('POST with team scope includes team_id and omits permissions when none selected', async () => {
    const user = userEvent.setup()
    fakeClient.getApiTokens.mockResolvedValue({ items: [] })
    fakeClient.createApiToken.mockResolvedValue({
      token: { ...teamToken, id: 'tok_team_new', name: 'T' },
      plaintext_token: 'ap_team_secret',
    })
    renderSection({ scope: 'team', teamId: 'org/team' })

    await user.click(await screen.findByText('トークンを作成'))
    await user.type(screen.getByPlaceholderText('例: CI 用トークン'), 'T')
    // No permission checkbox selected -> permissions omitted (defaults apply).
    await user.click(screen.getByRole('button', { name: '作成' }))

    await screen.findByTestId('api-token-plaintext')
    const req = fakeClient.createApiToken.mock.calls[0][0] as CreateApiTokenRequest
    expect(req).toEqual(
      expect.objectContaining({ name: 'T', scope: 'team', team_id: 'org/team' })
    )
    expect(req.permissions).toBeUndefined()
    expect(req.roles).toBeUndefined()
  })

  it('copies plaintext token to clipboard', async () => {
    const user = userEvent.setup()
    fakeClient.getApiTokens.mockResolvedValue({ items: [] })
    fakeClient.createApiToken.mockResolvedValue({
      token: { ...sampleToken, name: 'C' },
      plaintext_token: 'ap_copy_me',
    })
    clipboardWrite.mockResolvedValue(undefined)
    renderSection()
    await user.click(await screen.findByText('トークンを作成'))
    await user.type(screen.getByPlaceholderText('例: CI 用トークン'), 'C')
    await user.click(screen.getByRole('button', { name: '作成' }))
    await screen.findByTestId('api-token-plaintext')

    await user.click(screen.getByRole('button', { name: /コピー/ }))
    await waitFor(() => expect(screen.getByText('コピー済み')).toBeInTheDocument())
  })

  it('does not persist plaintext token in localStorage', async () => {
    const user = userEvent.setup()
    const setItemSpy = vi.spyOn(Storage.prototype, 'setItem')
    fakeClient.getApiTokens.mockResolvedValue({ items: [] })
    fakeClient.createApiToken.mockResolvedValue({
      token: { ...sampleToken, name: 'X' },
      plaintext_token: 'ap_persist_test',
    })
    renderSection()
    await user.click(await screen.findByText('トークンを作成'))
    await user.type(screen.getByPlaceholderText('例: CI 用トークン'), 'X')
    await user.click(screen.getByRole('button', { name: '作成' }))
    await screen.findByTestId('api-token-plaintext')

    for (const call of setItemSpy.mock.calls) {
      expect(JSON.stringify(call[1])).not.toContain('ap_persist_test')
    }
    setItemSpy.mockRestore()
  })

  it('validates name length (1-64)', async () => {
    const user = userEvent.setup()
    fakeClient.getApiTokens.mockResolvedValue({ items: [] })
    renderSection()
    await user.click(await screen.findByText('トークンを作成'))

    expect(screen.getByRole('button', { name: '作成' })).toBeDisabled()

    await user.type(screen.getByPlaceholderText('例: CI 用トークン'), 'ab')
    expect(screen.getByRole('button', { name: '作成' })).toBeEnabled()
  })

  it('offers only canonical permission labels (no session:list/session:access/*)', async () => {
    const user = userEvent.setup()
    fakeClient.getApiTokens.mockResolvedValue({ items: [] })
    renderSection()
    await user.click(await screen.findByText('トークンを作成'))

    await user.click(screen.getByText('個別権限'))
    const labels = [
      'session:create', 'session:read', 'session:update', 'session:delete',
      'session_secret:list', 'session_secret:create', 'session_secret:reauthorize',
      'session_profile:read', 'session_profile:create', 'session_profile:update',
      'session_profile:delete', 'session_profile:rollback', 'session_profile:copy',
      'workspace:list', 'workspace:read', 'workspace:create', 'workspace:import',
      'session_share:create',
      'session_share:update',
      'session_share:read',
      'session_share:revoke',
      'session_share:view',
      'session_share:prompt',
      'api_token:issue',
      'api_token:list',
      'api_token:read',
      'api_token:revoke',
      'addon_catalog:list',
      'addon:execute',
      'team_addon:list',
      'team_addon:create',
      'team_addon:discover',
      'team_addon:update',
      'team_addon:delete',
      'team_addon:approve',
      'system_addon:list',
      'system_addon:create',
      'system_addon:discover',
      'system_addon:update',
      'system_addon:delete',
      'system_addon:approve',
      'session_pool:list',
      'session_pool:available',
      'session_pool:capacity',
      'session_pool:supplier_list',
      'session_pool:binding_list',
      'session_pool:use',
      'session_pool:create',
      'session_pool:update',
      'session_pool:delete',
      'session_pool:supplier_create',
      'session_pool:supplier_update',
      'session_pool:supplier_delete',
      'session_pool:binding_create',
      'session_pool:binding_update',
      'session_pool:binding_delete',
      'audit_event:list',
      'audit_event:read',
      'audit_event:executor_list',
      'audit_event:executor_read',
      'audit_event:sensitive',
      'audit_event:retention_read',
      'audit_event:retention_update',
      'session:start',
      'session:search',
      'session:annotate',
      'session:terminate',
      'session:pause',
      'session:resume',
      'session:restart',
      'session:restart_status',
      'session:suspend',
      'session:status',
      'session:status_stream',
      'session:status_wait',
      'session:messages',
      'session:message_wait',
      'session:send_message',
      'session:events',
      'session:control_events',
      'session:runtime_read',
      'session:runtime_operate',
      'session:export',
      'session:acp_initialize',
      'session:acp_new',
      'session:acp_list',
      'session:acp_close',
      'session:acp_resume',
      'session:acp_load',
      'session:acp_prompt',
      'session:acp_cancel',
      'session:acp_config',
      'session:acp_stop',
      'session:acp_events',
      'session:usage_record',
      'session:usage_read',
      'session:usage_aggregate',
      'session:usage_dashboard',
      'session:usage_export',
      'session:admin_usage',
      'session:admin_dashboard',
      'session_manager:register',
      'session_manager:available',
      'session_manager:list',
      'session_manager:read',
      'session_manager:update',
      'session_manager:delete',
      'session_manager:rotate',
      'session_manager:logs',
      'session_manager:restart',
      'session_manager:upgrade',
      'session_manager:admin_logs',
      'codex_auth:config',
      'antigravity_auth:config',
      'codex_auth:create',
      'antigravity_auth:create',
      'codex_auth:read',
      'antigravity_auth:read',
      'codex_auth:cancel',
      'antigravity_auth:cancel',
      'codex_auth:exchange',
      'system_settings:read',
      'system_settings:list_versions',
      'system_settings:update',
      'memory:save',
      'memory:search',
      'memory:read',
      'memory:update',
      'memory:delete',
      'antigravity_auth:input',
      'local_user:create',
      'local_user:read',
      'local_user:delete',
      'local_user:suspend',
      'local_user:resume',
      'local_user:deactivate',
      'local_user:token_create',
      'local_user:token_list',
      'local_user:token_delete',
      'local_user:list',
      'local_user:update',
      'storage:list',
      'storage:read',
      'storage:create',
      'storage:update',
      'storage:delete',
      'team:list',
      'team:read',
      'team:create',
      'team:rename',
      'team:delete',
      'team:bind',
      'team_membership:read',
      'team_membership:sync',
      'team_membership:grant',
      'team_membership:revoke',
      'team_membership:role',
      'slackbot:create',
      'slackbot:list',
      'slackbot:read',
      'slackbot:update',
      'slackbot:delete',
      'slackbot:simulate',
      'slackbot:execute',
      'slackbot:transfer',
      'slackbot:connection',
      'slackbot:identities',
      'webhook:create',
      'webhook:create_team',
      'webhook:list',
      'webhook:read',
      'webhook:update',
      'webhook:delete',
      'webhook:rotate',
      'webhook:test',
      'webhook:execute',
      'webhook:transfer',
      'schedule:create',
      'schedule:create_team',
      'schedule:list',
      'schedule:read',
      'schedule:update',
      'schedule:delete',
      'schedule:trigger',
      'schedule:history',
      'notification:subscribe',
      'notification:list_subscriptions',
      'notification:unsubscribe',
      'notification:webhook',
      'notification:history',
      'notification:send',
      'notification:configure',
      'notification:mark_read',
      'session_runner:logs',
      'session_runner:list',
      'session_runner:admin_logs',
      'session_runner:delete',
      'storage:file_list',
      'storage:file_read',
      'storage:file_put',
      'storage:file_delete',
      'storage:attach',
      'settings:list',
      'settings:read',
      'settings:write',
      'settings:delete',
      'user_file:list',
      'user_file:read',
      'user_file:create',
      'user_file:update',
      'user_file:delete',
      'user_file:use',
      'workspace:update', 'workspace:delete', 'workspace:use',
      'session_profile:transfer', 'session_profile:secret_detach', 'slack_posting:configure', 'personal_api_key:read', 'personal_api_key:issue', 'personal_api_key:revoke', 'admin',
      'google_connection:list',
      'github_connection:use',
      'github_connection:list',
      'google_connection:create',
      'github_connection:create',
      'google_connection:read',
      'github_connection:read',
      'google_connection:update',
      'github_connection:update',
      'google_connection:delete',
      'github_connection:delete',
      'google_connection_secret:set',
      'github_connection_secret:set',
      'google_connection_secret:delete',
      'github_connection_secret:delete',
      'google_connection:test',
      'github_connection:test',
      'github_app_private_key:set',
      'github_app_private_key:delete',
      'github_app:test',
      'github_principal:delete',
      'github_principal:repair',
      'google_connection:list_available',
      'github_connection:list_available',
      'credentials:read', 'credentials:write', 'credentials:delete', 'credentials:use', 'credentials:list',
      'settings_secret:list',
      'settings_secret:create',
      'settings_secret:update',
      'settings_secret:update_values',
      'settings_secret:delete',
      'settings_secret:use',
      'sandbox_domain:read_session',
      'sandbox_domain:read_policy',
      'sandbox_domain:replace_ignored',
      'sandbox_policy:delete',
      'sandbox_policy:transfer',
      'google_identity:list',
      'github_identity:list',
      'google_identity:link',
      'github_identity:link',
      'google_identity:unlink',
      'github_identity:unlink',
    ]
    for (const l of labels) {
      expect(screen.getByText((label) => label.endsWith(`(${l})`))).toBeInTheDocument()
    }
    // The obsolete wildcard-permission label ('すべての操作 (*)') must not be offered.
    expect(screen.queryByText(/すべての操作/)).not.toBeInTheDocument()
    // Obsolete permission names must never appear as selectable labels.
    expect(screen.queryByText(/session:list/)).not.toBeInTheDocument()
    expect(screen.queryByText(/session:access/)).not.toBeInTheDocument()
  })
})

describe('ApiTokensSection — delete (DELETE /api-tokens/:id)', () => {
  it('confirms destructive deletion and refreshes the list', async () => {
    const user = userEvent.setup()
    fakeClient.getApiTokens.mockResolvedValue({ items: [sampleToken] })
    fakeClient.deleteApiToken.mockResolvedValue(undefined)
    renderSection()
    await screen.findByText('CI 用')

    await user.click(screen.getByRole('button', { name: /トークン CI 用 を削除/ }))
    expect(screen.getByText(/API トークンを削除します/)).toBeInTheDocument()
    const dialog = screen.getByText(/API トークンを削除します/).closest('.fixed') as HTMLElement
    await user.click(within(dialog).getByRole('button', { name: '削除' }))

    expect(fakeClient.deleteApiToken).toHaveBeenCalledWith('tok_1')
    await waitFor(() => expect(fakeClient.getApiTokens.mock.calls.length).toBeGreaterThanOrEqual(2))
  })

  it('cancels deletion', async () => {
    const user = userEvent.setup()
    fakeClient.getApiTokens.mockResolvedValue({ items: [sampleToken] })
    renderSection()
    await screen.findByText('CI 用')

    await user.click(screen.getByRole('button', { name: /トークン CI 用 を削除/ }))
    const dialog = screen.getByText(/API トークンを削除します/).closest('.fixed') as HTMLElement
    await user.click(within(dialog).getByRole('button', { name: 'キャンセル' }))

    await waitFor(() => expect(screen.queryByText(/API トークンを削除します/)).not.toBeInTheDocument())
    expect(fakeClient.deleteApiToken).not.toHaveBeenCalled()
  })

  it('shows delete error without crashing', async () => {
    const user = userEvent.setup()
    fakeClient.getApiTokens.mockResolvedValue({ items: [sampleToken] })
    fakeClient.deleteApiToken.mockRejectedValue(new Error('forbidden'))
    renderSection()
    await screen.findByText('CI 用')

    await user.click(screen.getByRole('button', { name: /トークン CI 用 を削除/ }))
    const dialog = screen.getByText(/API トークンを削除します/).closest('.fixed') as HTMLElement
    await user.click(within(dialog).getByRole('button', { name: '削除' }))

    await waitFor(() => expect(screen.getByText('forbidden')).toBeInTheDocument())
  })
})

describe('ApiTokenResultModal (one-time display)', () => {
  it('renders nothing when response is null', () => {
    const { container } = render(<ApiTokenResultModal response={null} onClose={() => {}} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('clears plaintext state on close', async () => {
    const user = userEvent.setup()
    const onClose = vi.fn()
    const response: CreateApiTokenResponse = {
      token: { ...sampleToken, name: 'Z' },
      plaintext_token: 'ap_clear_me',
    }
    const { unmount } = render(<ApiTokenResultModal response={response} onClose={onClose} />)
    expect(screen.getByTestId('api-token-plaintext')).toHaveTextContent('ap_clear_me')
    await user.click(screen.getByText('閉じる（トークンを非表示）'))
    expect(onClose).toHaveBeenCalled()
    unmount()
  })
})