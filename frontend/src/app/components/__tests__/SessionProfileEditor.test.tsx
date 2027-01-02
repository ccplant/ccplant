import { render, screen, fireEvent, waitFor, cleanup } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import SessionProfileEditor from '../SessionProfileEditor'

const mocks = vi.hoisted(() => ({
  scope: () => ({ scope: 'user' }),
  create: vi.fn().mockResolvedValue(undefined),
  update: vi.fn().mockResolvedValue(undefined),
  rollback: vi.fn().mockResolvedValue({ id: 'profile', version: 4, name: 'Restored', created_at: '', updated_at: '', config: {} }),
  client: {
    getStorages: vi.fn().mockResolvedValue({ storages: [{ id: 'shared', name: 'Shared files' }], total: 1 }),
    getApiTokenRoles: vi.fn().mockResolvedValue([{ id: "custom-read", label: "Custom read", resource: "custom", resource_label: "Custom", permissions: ["session:read"] }]),
    getSandboxPolicies: vi.fn().mockResolvedValue({ sandbox_policies: [] }),
    getAvailableSessionPools: vi.fn().mockResolvedValue([]),
    getSessionProfiles: vi.fn().mockResolvedValue({ session_profiles: [] }),
    getSessionProfileVersions: vi.fn().mockResolvedValue({ versions: [
      { id: 'profile', version: 3, name: 'Current', created_at: '', updated_at: '2026-01-03T00:00:00Z', config: {} },
      { id: 'profile', version: 2, name: 'Previous', created_at: '', updated_at: '2026-01-02T00:00:00Z', config: {} },
    ] }),
    getUserInfo: vi.fn().mockResolvedValue({ principal_id: 'user-1' }),
    listSettingsSecrets: vi.fn().mockResolvedValue([{ id: 'secret-1', name: 'Deploy key', keys: ['token'], version: 1 }]),
    listGitHubIdentities: vi.fn().mockResolvedValue({ identities: [{ id: 'identity-1', connection_id: 'connection-1', connection_name: 'GitHub Enterprise', login: 'octocat' }] }),
  },
}))
vi.mock('next/navigation', () => ({ usePathname: () => '/session-profiles/profile', useSearchParams: () => new URLSearchParams() }))
vi.mock('../../../contexts/TeamScopeContext', () => ({ useTeamScope: () => ({ getScopeParams: mocks.scope, availableTeams: ['org/team', 'org/other'] }) }))
vi.mock('../../../lib/agentapi-proxy-client', () => ({ createAgentAPIProxyClientFromStorage: () => ({ ...mocks.client, updateSessionProfile: mocks.update, createSessionProfile: mocks.create, rollbackSessionProfile: mocks.rollback }) }))
vi.mock('../../../components/settings/MCPServerSettings', () => ({ MCPServerSettings: () => null }))
afterEach(() => { cleanup(); vi.clearAllMocks() })

describe('SessionProfileEditor storage', () => {
  it('selects session state components and agents', async () => {
    render(<SessionProfileEditor section="storages" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'State', scope: 'user', created_at: '', updated_at: '', config: {} }} />)
    await screen.findByRole('option', { name: 'Shared files' })
    fireEvent.click(screen.getByLabelText('有効'))
    expect((screen.getByLabelText('Codex（非対応）') as HTMLInputElement).disabled).toBe(true)
    fireEvent.change(screen.getByLabelText('保存先Storage'), { target: { value: 'shared' } })
    fireEvent.click(screen.getByLabelText(/作業ディレクトリ/))
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config.session_state).toEqual({
      enabled: true,
      storage_id: 'shared',
      components: ['agent_state', 'workspace'],
      agents: ['claude'],
    })
  })

  it('loads mounts, saves edits, and removes the final attachment', async () => {
    render(<SessionProfileEditor section="storages" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Storage', scope: 'team', team_id: 'org/team', created_at: '', updated_at: '', config: { params: { storages: [{ storage_id: 'shared', mount_path: '/data', read_only: false }] } } }} />)
    await waitFor(() => expect(mocks.client.getStorages).toHaveBeenCalledWith({ scope: 'team', team_id: 'org/team' }))
    fireEvent.change(screen.getByLabelText('マウント先'), { target: { value: '/home/agentapi/shared' } })
    fireEvent.click(screen.getByLabelText('読み取り専用'))
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config.params.storages).toEqual([{ storage_id: 'shared', mount_path: '/home/agentapi/shared', read_only: true }])
    fireEvent.click(screen.getByRole('button', { name: '取り外す' }))
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(2))
    expect(mocks.update.mock.calls[1][1].config.params.storages).toEqual([])
  })
})

describe('SessionProfileEditor version history', () => {
  it('rolls a retained revision forward as a new current version', async () => {
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const onSuccess = vi.fn()
    render(<SessionProfileEditor section="history" onClose={vi.fn()} onSuccess={onSuccess} editingProfile={{ id: 'profile', version: 3, name: 'Current', scope: 'user', created_at: '', updated_at: '', config: {} }} />)

    expect(await screen.findByText('v3')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'この版へロールバック' }))
    await waitFor(() => expect(mocks.rollback).toHaveBeenCalledWith('profile', 2))
    expect(onSuccess).toHaveBeenCalledWith(expect.objectContaining({ version: 4 }))
  })
})

describe('SessionProfileEditor legacy pool settings', () => {
  it('loads pool choices for the team that owns the profile', async () => {
    mocks.client.getAvailableSessionPools.mockResolvedValueOnce([{ name: 'team-pool', enabled: true }])
    render(<SessionProfileEditor section="pool" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Team', scope: 'team', team_id: 'org/team', created_at: '', updated_at: '', config: {} }} />)

    expect(await screen.findByRole('option', { name: 'team-pool' })).toBeVisible()
    expect(mocks.client.getAvailableSessionPools).toHaveBeenCalledWith('org/team')
  })

  it('returns the saved profile without closing the editor', async () => {
    const saved = { id: 'profile', name: 'Saved', created_at: '', updated_at: '', config: {} }
    const onSuccess = vi.fn()
    const onClose = vi.fn()
    mocks.update.mockResolvedValueOnce(saved)
    render(<SessionProfileEditor section="basic" onClose={onClose} onSuccess={onSuccess} editingProfile={{ id: 'profile', name: 'Original', created_at: '', updated_at: '', config: {} }} />)
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(onSuccess).toHaveBeenCalledWith(saved))
    expect(onClose).not.toHaveBeenCalled()
  })

  it('shows a legacy pool and removes it when automatic selection is saved', async () => {
    render(<SessionProfileEditor section="pool" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Legacy', created_at: '', updated_at: '', config: { params: { pool: 'managed', auth_proxy: true } } }} />)
    const select = screen.getByLabelText('Session Runner Pool')
    expect(select).toHaveValue('managed')
    fireEvent.change(select, { target: { value: '' } })
    fireEvent.submit(select.closest('form')!)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    const config = mocks.update.mock.calls[0][1].config
    expect(config).not.toHaveProperty('pool')
    expect(config.params).not.toHaveProperty('pool')
    expect(config.params.auth_proxy).toBe(true)
  })

  it.each([
    { config: { params: { pool: 'managed' } }, expected: 'managed' },
    { config: { pool: 'fly-dev', params: { pool: 'managed' } }, expected: 'fly-dev' },
  ])('saves the effective pool in the canonical field: $expected', async ({ config, expected }) => {
    render(<SessionProfileEditor section="pool" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Legacy', created_at: '', updated_at: '', config }} />)
    const select = screen.getByLabelText('Session Runner Pool')
    expect(select).toHaveValue(expected)
    fireEvent.submit(select.closest('form')!)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config.pool).toBe(expected)
    expect(mocks.update.mock.calls[0][1].config.params).not.toHaveProperty('pool')
  })
})

describe('SessionProfileEditor authentication', () => {
  it('loads selections, saves changes, and restores inheritance', async () => {
    mocks.client.listSettingsSecrets.mockResolvedValueOnce([
      { id: 'claude-gateway', name: 'Claude gateway', keys: ['claude_base_url', 'claude_api_key'], tags: ['compatible-api-settings'], version: 1 },
    ])
    render(<SessionProfileEditor section="authentication" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Test', created_at: '', updated_at: '', config: { params: { codex_auth_mode: 'openai_compatible', claude_auth_mode: 'bedrock' } } }} />)
    expect(screen.getByLabelText('Codex の認証方法')).toHaveValue('openai_compatible')
    expect(screen.getByLabelText('Claude Code の認証方法')).toHaveValue('bedrock')
    fireEvent.change(screen.getByLabelText('Codex の認証方法'), { target: { value: 'auth_json' } })
    fireEvent.change(screen.getByLabelText('Claude Code の認証方法'), { target: { value: 'anthropic_compatible' } })
    await screen.findByRole('option', { name: 'Claude gateway' })
    fireEvent.change(screen.getByLabelText('Claude Code の互換 API シークレット'), { target: { value: 'claude-gateway' } })
    fireEvent.submit(screen.getByLabelText('Codex の認証方法').closest('form')!)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config.params).toMatchObject({ codex_auth_mode: 'auth_json', claude_auth_mode: 'anthropic_compatible' })
    fireEvent.change(screen.getByLabelText('Codex の認証方法'), { target: { value: '' } })
    fireEvent.change(screen.getByLabelText('Claude Code の認証方法'), { target: { value: '' } })
    fireEvent.submit(screen.getByLabelText('Codex の認証方法').closest('form')!)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(2))
    expect(mocks.update.mock.calls[1][1].config.params).not.toHaveProperty('codex_auth_mode')
    expect(mocks.update.mock.calls[1][1].config.params).not.toHaveProperty('claude_auth_mode')
  })

  it('saves independent default models for each authentication method', async () => {
    render(<SessionProfileEditor section="models" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Models', created_at: '', updated_at: '', config: { params: { codex_default_models: { auth_json: 'account-model' }, claude_default_models: { bedrock: 'bedrock-model' } } } }} />)
    const target = screen.getByLabelText('デフォルトモデルの認証方式')
    const model = screen.getByLabelText('認証方式別のデフォルトモデル')
    expect(target).toHaveValue('codex:auth_json')
    expect(model).toHaveValue('account-model')
    fireEvent.change(target, { target: { value: 'claude:bedrock' } })
    expect(model).toHaveValue('bedrock-model')
    fireEvent.change(target, { target: { value: 'codex:openai_compatible' } })
    fireEvent.change(model, { target: { value: 'gateway-model' } })
    fireEvent.change(target, { target: { value: 'claude:oauth' } })
    fireEvent.change(model, { target: { value: 'oauth-model' } })
    fireEvent.change(target, { target: { value: 'codex:all' } })
    fireEvent.change(model, { target: { value: 'codex-fallback' } })
    fireEvent.change(target, { target: { value: 'claude:all' } })
    fireEvent.change(model, { target: { value: 'claude-fallback' } })
    fireEvent.submit(model.closest('form')!)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config.params).toMatchObject({
      codex_default_models: { auth_json: 'account-model', openai_compatible: 'gateway-model' },
      claude_default_models: { oauth: 'oauth-model', bedrock: 'bedrock-model' },
    })
    expect(mocks.update.mock.calls[0][1].config.environment).toMatchObject({
      CODEX_MODEL: 'codex-fallback',
      ANTHROPIC_MODEL: 'claude-fallback',
    })
  })
})

describe('SessionProfileEditor secrets', () => {
  it('keeps individual selections across key searches', async () => {
    mocks.client.listSettingsSecrets.mockResolvedValueOnce([
      { id: 'secret-1', name: 'Deploy key', keys: ['TOKEN', 'OTHER', 'FILE'], version: 1 },
    ])
    render(<SessionProfileEditor section="secrets" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Secrets', created_at: '', updated_at: '', config: {} }} />)
    const search = await screen.findByLabelText('キー名で検索')
    expect(screen.getByText('TOKEN').closest('details')).not.toHaveAttribute('open')
    for (const key of ['TOKEN', 'FILE']) {
      fireEvent.change(search, { target: { value: key.toLowerCase() } })
      expect(screen.queryByText('OTHER')).toBeNull()
      fireEvent.click(screen.getByLabelText(key))
    }
    fireEvent.submit(search.closest('form')!)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config.secret_keys).toEqual({ 'secret-1': ['TOKEN', 'FILE'] })
  })

  it('selects a settings secret and saves its reference', async () => {
    render(<SessionProfileEditor section="secrets" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Secrets', created_at: '', updated_at: '', config: {} }} />)
    const secret = await screen.findByRole('checkbox', { name: /Deploy key/ })
    fireEvent.click(secret)
    fireEvent.submit(secret.closest('form')!)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config.secret_ids).toEqual(['secret-1'])
  })
})

describe('SessionProfileEditor inheritance', () => {
  it('lists team profiles as parents for a personal profile', async () => {
    mocks.client.getSessionProfiles.mockResolvedValueOnce({ session_profiles: [{
      id: 'team-parent', name: 'Shared parent', scope: 'team', team_id: 'org/team', created_at: '', updated_at: '', config: {},
    }] })
    render(<SessionProfileEditor section="inheritance" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'personal-child', name: 'Child', scope: 'user', created_at: '', updated_at: '', config: {} }} />)
    expect(await screen.findByRole('option', { name: 'チーム: org/team / Shared parent' })).toBeVisible()
    expect(mocks.client.getSessionProfiles).toHaveBeenCalledWith({ scope: 'user', include_available_team_profiles: true })
    fireEvent.change(screen.getByLabelText('設定ソースプロファイル'), { target: { value: 'team-parent' } })
    fireEvent.submit(screen.getByLabelText('設定ソースプロファイル').closest('form')!)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config.source_session_profile_id).toBe('team-parent')
  })
})

describe('SessionProfileEditor runtime', () => {
  it('loads and saves authorized teams for a personal profile', async () => {
    render(<SessionProfileEditor section="runtime" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{
      id: 'profile', name: 'Runtime', created_at: '', updated_at: '',
      config: { authorized_team_ids: ['acme/platform'] },
    }} />)
    const teams = screen.getByLabelText('認可するチーム')
    expect(teams).toHaveValue('acme/platform')
    fireEvent.change(teams, { target: { value: 'acme/platform\nacme/infrastructure' } })
    fireEvent.submit(teams.closest('form')!)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config.authorized_team_ids).toEqual(['acme/platform', 'acme/infrastructure'])
  })

  it('loads and saves the command wrapper', async () => {
    render(<SessionProfileEditor section="runtime" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{
      id: 'profile', name: 'Runtime', created_at: '', updated_at: '',
      config: { command_wrapper_template: 'exec env OLD=1 {{ .Command }}' },
    }} />)
    const wrapper = screen.getByLabelText('コマンドラッパー')
    expect(wrapper).toHaveValue('exec env OLD=1 {{ .Command }}')
    fireEvent.change(wrapper, { target: { value: 'exec env WRAPPED=1 {{ .Command }}' } })
    fireEvent.submit(wrapper.closest('form')!)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config).toMatchObject({
      command_wrapper_template: 'exec env WRAPPED=1 {{ .Command }}',
    })
  })

  it('rejects a wrapper without exactly one command action', async () => {
    render(<SessionProfileEditor section="runtime" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Runtime', created_at: '', updated_at: '', config: {} }} />)
    const wrapper = screen.getByLabelText('コマンドラッパー')
    fireEvent.change(wrapper, { target: { value: 'echo no command' } })
    fireEvent.submit(wrapper.closest('form')!)
    expect(await screen.findByRole('alert')).toHaveTextContent('{{ .Command }} を1回だけ指定してください')
    expect(mocks.update).not.toHaveBeenCalled()
  })
})

describe('SessionProfileEditor system prompt', () => {
  it('loads and saves agent instructions', async () => {
    render(<SessionProfileEditor section="system-prompt" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{
      id: 'profile', name: 'Instructions', created_at: '', updated_at: '',
      config: { source_session_profile_id: 'base-profile', system_prompt: '# Old instructions', system_prompt_mode: 'append' },
    }} />)
    const prompt = screen.getByLabelText('エージェントへの指示')
    expect(prompt).toHaveValue('# Old instructions')
    expect(screen.getByLabelText('ベースプロファイルの指示')).toHaveValue('append')
    fireEvent.change(prompt, { target: { value: '# New instructions' } })
    fireEvent.submit(prompt.closest('form')!)
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config).toMatchObject({ system_prompt: '# New instructions', system_prompt_mode: 'append' })
  })
})

describe('SessionProfileEditor repository selector', () => {
  it('creates a profile with multiple repository selectors', async () => {
    render(<SessionProfileEditor createScope={{ scope: 'user' }} onClose={vi.fn()} onSuccess={vi.fn()} />)
    fireEvent.change(screen.getByPlaceholderText('例: my-profile'), { target: { value: 'Repo profile' } })
    fireEvent.change(screen.getByLabelText('リポジトリ自動選択'), { target: { value: 'org/repo\norg/web' } })
    fireEvent.click(screen.getByRole('button', { name: '作成' }))
    await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1))
    expect(mocks.create.mock.calls[0][0].selector_repositories).toEqual(['org/repo', 'org/web'])
    expect(mocks.create.mock.calls[0][0].selector_tags).toBeUndefined()
  })

  it('normalizes the legacy repo selector and preserves other selectors', async () => {
    render(<SessionProfileEditor onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{
      id: 'profile',
      name: 'Repo profile',
      created_at: '',
      updated_at: '',
      selector_tags: { repo: 'legacy/repo', env: 'dev' },
    }} />)
    expect(screen.getByLabelText('リポジトリ自動選択')).toHaveValue('legacy/repo')
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].selector_tags).toEqual({ env: 'dev' })
    expect(mocks.update.mock.calls[0][1].selector_repositories).toEqual(['legacy/repo'])
  })
})

it('requires a secret for an explicitly selected compatible API', async () => {
  render(<SessionProfileEditor section="authentication" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Test', created_at: '', updated_at: '', config: {} }} />)
  fireEvent.change(screen.getByLabelText('Codex の認証方法'), { target: { value: 'openai_compatible' } })
  const select = screen.getByLabelText('Codex の互換 API シークレット')
  expect(select).toBeRequired()
  expect(screen.getByRole('option', { name: 'シークレットを選択' })).toBeDisabled()
  expect(screen.getByRole('button', { name: '互換 API シークレットを新規作成' })).toBeEnabled()
  fireEvent.submit(select.closest('form')!)
  expect(screen.getByText('Codex の互換 API シークレットを選択してください')).toBeVisible()
  expect(mocks.update).not.toHaveBeenCalled()
})

it('saves and restores team settings inheritance', async () => {
  render(<SessionProfileEditor section="inheritance" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Test', created_at: '', updated_at: '', config: { settings_team_id: 'org/team' } }} />)
  expect(screen.getByLabelText('ベースにする設定')).toHaveValue('org/team')
  fireEvent.change(screen.getByLabelText('ベースにする設定'), { target: { value: 'org/other' } })
  fireEvent.submit(screen.getByLabelText('ベースにする設定').closest('form')!)
  await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
  expect(mocks.update.mock.calls[0][1].config.settings_team_id).toBe('org/other')
  fireEvent.change(screen.getByLabelText('ベースにする設定'), { target: { value: '' } })
  fireEvent.submit(screen.getByLabelText('ベースにする設定').closest('form')!)
  await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(2))
  expect(mocks.update.mock.calls[1][1].config).not.toHaveProperty('settings_team_id')
})

it('retains edits between sections, discards all edits, and preserves API-only fields', async () => {
  const profile = { id: 'profile', name: 'Original', created_at: '', updated_at: '', config: { reuse_session: true, initial_message_template: 'Hello', params: { auth_proxy: true, credential_source: 'none' as const } } }
  const props = { editingProfile: profile, onClose: vi.fn(), onSuccess: vi.fn() }
  const { rerender } = render(<SessionProfileEditor {...props} section="basic" />)
  fireEvent.change(screen.getByDisplayValue('Original'), { target: { value: 'Changed' } })
  rerender(<SessionProfileEditor {...props} section="models" />)
  expect(screen.queryByDisplayValue('Changed')).not.toBeInTheDocument()
  const target = screen.getByLabelText('デフォルトモデルの認証方式')
  const model = screen.getByLabelText('認証方式別のデフォルトモデル')
  fireEvent.change(model, { target: { value: 'gpt-test' } })
  fireEvent.change(target, { target: { value: 'claude:all' } })
  fireEvent.change(model, { target: { value: 'claude-test' } })
  rerender(<SessionProfileEditor {...props} section="basic" />)
  expect(screen.getByDisplayValue('Changed')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: '保存' }))
  await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
  expect(mocks.update.mock.calls[0][1]).toMatchObject({ name: 'Changed', config: { reuse_session: true, initial_message_template: 'Hello', environment: { CODEX_MODEL: 'gpt-test', ANTHROPIC_MODEL: 'claude-test' }, params: { auth_proxy: true, credential_source: 'none' as const } } })
  fireEvent.change(screen.getByDisplayValue('Changed'), { target: { value: 'Discard this' } })
  fireEvent.click(screen.getByRole('button', { name: '破棄' }))
  expect(screen.getByDisplayValue('Original')).toBeInTheDocument()
  rerender(<SessionProfileEditor {...props} section="models" />)
  expect(screen.getByLabelText('デフォルトモデルの認証方式')).toHaveValue('codex:all')
  expect(screen.getByLabelText('認証方式別のデフォルトモデル')).toHaveValue('')
})

it('loads agent-specific models and keeps them out of the general environment editor', () => {
  const profile = { id: 'profile', name: 'Models', created_at: '', updated_at: '', config: { environment: { CODEX_MODEL: 'gpt-profile', ANTHROPIC_MODEL: 'claude-profile', KEEP_ME: 'yes' } } }
  const props = { editingProfile: profile, onClose: vi.fn(), onSuccess: vi.fn() }
  const { rerender } = render(<SessionProfileEditor {...props} section="models" />)
  const target = screen.getByLabelText('デフォルトモデルの認証方式')
  const model = screen.getByLabelText('認証方式別のデフォルトモデル')
  expect(target).toHaveValue('codex:all')
  expect(model).toHaveValue('gpt-profile')
  fireEvent.change(target, { target: { value: 'claude:all' } })
  expect(model).toHaveValue('claude-profile')
  rerender(<SessionProfileEditor {...props} section="environment" />)
  expect(screen.getByDisplayValue('KEEP_ME')).toBeInTheDocument()
  expect(screen.queryByDisplayValue('CODEX_MODEL')).not.toBeInTheDocument()
  expect(screen.queryByDisplayValue('ANTHROPIC_MODEL')).not.toBeInTheDocument()
})

it('shows write-only environment keys without sending blank replacement values', async () => {
  render(<SessionProfileEditor section="environment" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{
    id: 'profile', name: 'Environment', created_at: '', updated_at: '',
    config: { environment_keys: ['TOKEN', 'CODEX_MODEL'] },
  }} />)
  expect(screen.getByDisplayValue('TOKEN')).toBeInTheDocument()
  expect(screen.queryByDisplayValue('CODEX_MODEL')).not.toBeInTheDocument()
  expect(screen.getByPlaceholderText('保存済み（空欄なら保持）')).toHaveValue('')
  fireEvent.click(screen.getByRole('button', { name: '保存' }))
  await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
  expect(mocks.update.mock.calls[0][1].config).not.toHaveProperty('environment')
})

it('does not prefill agent-specific fields from the legacy shared model', () => {
  render(<SessionProfileEditor section="models" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Legacy', created_at: '', updated_at: '', config: { params: { model: 'legacy-model' } } }} />)
  const target = screen.getByLabelText('デフォルトモデルの認証方式')
  const model = screen.getByLabelText('認証方式別のデフォルトモデル')
  expect(model).toHaveValue('')
  fireEvent.change(target, { target: { value: 'claude:all' } })
  expect(model).toHaveValue('')
})

it('saves profile files registered in the files section', async () => {
  render(<SessionProfileEditor section="files" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{
    id: 'profile', name: 'Files', created_at: '', updated_at: '',
    config: { files: [{ name: 'Existing', path: '/home/agentapi/keep.txt', content: 'keep' }] },
  }} />)
  fireEvent.click(screen.getByRole('button', { name: 'ファイルを追加' }))
  const nameInputs = screen.getAllByLabelText('表示名')
  const pathInputs = screen.getAllByLabelText('配置パス')
  const contentInputs = screen.getAllByLabelText('内容')
  const permissionInputs = screen.getAllByLabelText('パーミッション')
  fireEvent.change(nameInputs[1], { target: { value: 'SSH key' } })
  fireEvent.change(pathInputs[1], { target: { value: '/home/agentapi/.ssh/id_ed25519' } })
  fireEvent.change(contentInputs[1], { target: { value: 'private-key' } })
  fireEvent.change(permissionInputs[1], { target: { value: '0600' } })
  fireEvent.submit(pathInputs[1].closest('form')!)
  await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
  expect(mocks.update.mock.calls[0][1].config.files).toEqual([
    { name: 'Existing', path: '/home/agentapi/keep.txt', content: 'keep', permissions: undefined },
    { name: 'SSH key', path: '/home/agentapi/.ssh/id_ed25519', content: 'private-key', permissions: '0600' },
  ])
})

it('shows stored profile file content as write-only and omits it when unchanged', async () => {
  render(<SessionProfileEditor section="files" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{
    id: 'profile', name: 'Files', created_at: '', updated_at: '',
    config: { files: [{ name: 'SSH key', path: '/home/agentapi/.ssh/id_ed25519', has_content: true, permissions: '0600' }] },
  }} />)
  expect(screen.getByPlaceholderText('保存済み（空欄なら保持）')).toHaveValue('')
  expect(screen.getByText('内容は再表示されません。変更する場合だけ入力してください。')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: '保存' }))
  await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
  expect(mocks.update.mock.calls[0][1].config.files).toEqual([{
    name: 'SSH key', path: '/home/agentapi/.ssh/id_ed25519', permissions: '0600',
  }])
})

it('saves repositories preloaded before agent startup', async () => {
  render(<SessionProfileEditor section="files" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{
    id: 'profile', name: 'Repositories', created_at: '', updated_at: '', config: {},
  }} />)
  fireEvent.click(screen.getByRole('button', { name: 'リポジトリを追加' }))
  fireEvent.change(screen.getByLabelText('リポジトリ'), { target: { value: 'acme/shared' } })
  fireEvent.change(screen.getByLabelText('配置先'), { target: { value: '/home/agentapi/workdir/shared' } })
  fireEvent.change(screen.getByLabelText('ブランチ（任意）'), { target: { value: 'develop' } })
  await screen.findByRole('option', { name: 'GitHub Enterprise (octocat)' })
  fireEvent.change(screen.getByLabelText('トークンコネクション'), { target: { value: 'connection-1' } })
  fireEvent.click(screen.getByRole('button', { name: '保存' }))
  await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
  expect(mocks.update.mock.calls[0][1].config.repositories).toEqual([{
    repository: 'acme/shared',
    path: '/home/agentapi/workdir/shared',
    branch: 'develop',
  }])
  expect(mocks.update.mock.calls[0][1].config.params.connection_id).toBe('connection-1')
})

it('creates in the scope from the URL and retains the draft after a save failure', async () => {
  const success = vi.fn()
  mocks.create.mockRejectedValueOnce(new Error('Save failed'))
  const { rerender } = render(<SessionProfileEditor createScope={{ scope: 'team', team_id: 'org/team' }} onClose={vi.fn()} onSuccess={success} />)
  fireEvent.change(screen.getByPlaceholderText('例: my-profile'), { target: { value: 'Team draft' } })
  fireEvent.click(screen.getByRole('button', { name: '作成' }))
  await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('Save failed'))
  expect(success).not.toHaveBeenCalled()
  expect(screen.getByDisplayValue('Team draft')).toBeInTheDocument()
  rerender(<SessionProfileEditor createScope={{ scope: 'team', team_id: 'org/team' }} section="inheritance" onClose={vi.fn()} onSuccess={success} />)
  expect(screen.queryByRole('option', { name: 'チーム: org/other' })).not.toBeInTheDocument()
  expect(screen.getByLabelText('ベースにする設定')).toHaveValue('org/team')
  fireEvent.click(screen.getByRole('button', { name: '作成' }))
  await waitFor(() => expect(success).toHaveBeenCalledOnce())
  expect(mocks.create.mock.calls[1][0]).toMatchObject({ name: 'Team draft', scope: 'team', team_id: 'org/team', config: { settings_team_id: 'org/team' } })
})

it('offers only compatible API tagged secrets and saves one reference', async () => {
  mocks.client.listSettingsSecrets.mockResolvedValueOnce([
    { id: 'untagged', name: 'Unrelated token', keys: ['type', 'api_key'], version: 1 },
    { id: 'gateway', name: 'Model gateway', keys: ['base_url', 'api_key'], tags: ['compatible-api-settings'], version: 1 },
  ])
  render(<SessionProfileEditor section="authentication" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{ id: 'profile', name: 'Gateway', scope: 'user', created_at: '', updated_at: '', config: {} }} />)
  fireEvent.click(screen.getByLabelText('Pi で互換 API を使う'))
  await screen.findByRole('option', { name: 'Model gateway' })
  expect(screen.queryByRole('option', { name: 'Unrelated token' })).not.toBeInTheDocument()
  fireEvent.change(screen.getByLabelText('Pi の互換 API シークレット'), { target: { value: 'gateway' } })
  fireEvent.click(screen.getByRole('button', { name: '保存' }))
  await waitFor(() => expect(mocks.update).toHaveBeenCalledWith('profile', expect.objectContaining({
    config: expect.objectContaining({ compatible_api_secret_ids: { pi: 'gateway' } }),
  })))
})

it('keeps a legacy profile connection until migration is selected', async () => {
  render(<SessionProfileEditor section="authentication" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{
    id: 'profile', name: 'Legacy', version: 3, scope: 'user', created_at: '', updated_at: '',
    config: {
      params: { codex_auth_mode: 'openai_compatible' },
      codex_connection: { mode: 'openai_compatible', authentication: 'api_key', has_api_key: true, base_url: 'https://gateway.example' },
    },
  }} />)
  const select = screen.getByLabelText('Codex の互換 API シークレット')
  expect(screen.getByRole('option', { name: '現在の接続を維持' })).toBeEnabled()
  fireEvent.submit(select.closest('form')!)
  await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
  expect(mocks.update.mock.calls[0][1]).not.toHaveProperty('migrate_compatible_api')
  expect(mocks.update.mock.calls[0][1].config).not.toHaveProperty('codex_connection')
  fireEvent.change(select, { target: { value: 'migrate-saved-connection' } })
  fireEvent.submit(select.closest('form')!)
  await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(2))
  expect(mocks.update.mock.calls[1][1]).toMatchObject({ migrate_compatible_api: ['codex'], migration_base_version: 3 })
  expect(mocks.update.mock.calls[1][1].config).not.toHaveProperty('codex_connection')
})

describe('SessionProfileEditor API token roles', () => {
  it('adds a direct permission alongside a role and clears a permission-only selection', async () => {
    const permission = 'session_profile:secret_detach'
    const profile = { id: 'profile', name: 'API grants', scope: 'user' as const, created_at: '', updated_at: '', config: { api_token_roles: ['custom-read'] } }
    const props = { section: 'runtime', onSuccess: vi.fn(), onClose: vi.fn() }
    const { rerender } = render(<SessionProfileEditor {...props} editingProfile={profile} />)
    fireEvent.change(screen.getByLabelText('個別権限を検索'), { target: { value: 'secret_detach' } })
    fireEvent.click(screen.getByLabelText(/session_profile:secret_detach/))
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config.api_token_roles).toEqual(['custom-read', permission])
    rerender(<SessionProfileEditor {...props} editingProfile={{ ...profile, config: { api_token_roles: [permission] } }} />)
    expect(screen.getByLabelText(/session_profile:secret_detach/)).toBeChecked()
    fireEvent.click(screen.getByLabelText(/session_profile:secret_detach/))
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(2))
    expect(mocks.update.mock.calls[1][1].config.api_token_roles).toEqual([])
  })

  it('saves a selected role and clears the final assigned role', async () => {
    const profile = { id: 'profile', name: 'API roles', scope: 'user' as const, created_at: '', updated_at: '', config: {} }
    const props = { section: 'runtime', onSuccess: vi.fn(), onClose: vi.fn() }
    const { rerender } = render(<SessionProfileEditor {...props} editingProfile={profile} />)
    fireEvent.click(await screen.findByRole('checkbox', { name: /Custom read/ }))
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(1))
    expect(mocks.update.mock.calls[0][1].config.api_token_roles).toEqual(['custom-read'])

    rerender(<SessionProfileEditor {...props} editingProfile={{ ...profile, config: { api_token_roles: ['custom-read'] } }} />)
    fireEvent.click(await screen.findByRole('checkbox', { name: /Custom read/ }))
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mocks.update).toHaveBeenCalledTimes(2))
    expect(mocks.update.mock.calls[1][1].config.api_token_roles).toEqual([])
  })
})

it.each([['DROP'], ['DROP', 'KEEP', 'CODEX_MODEL', 'ANTHROPIC_MODEL']])(
  'only removes explicitly deleted profile environment keys (%s)',
  async (...keys) => {
    render(<SessionProfileEditor section="environment" onClose={vi.fn()} onSuccess={vi.fn()} editingProfile={{
      id: 'profile', name: 'Environment', created_at: '', updated_at: '', config: { environment_keys: keys },
    }} />)
    fireEvent.click(screen.getByRole('button', { name: '環境変数 DROP を削除' }))
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mocks.update).toHaveBeenCalled())
    expect(mocks.update.mock.calls[0][1].config.remove_environment_keys).toEqual(['DROP'])
    expect(mocks.update.mock.calls[0][1].config.environment).toBeUndefined()
  }
)

it('keeps the deletion pending if the server returns the removed Pi binding', async () => {
  const profile = {
    id: 'profile', name: 'Environment', created_at: '', updated_at: '',
    config: {
      environment: {},
      environment_keys: ['KEEP'],
      secret_bindings: [{ kind: 'env', name: 'PI_MODEL', secret_id: 'secret', key: 'value' }],
    },
  }
  const onSuccess = vi.fn()
  mocks.update.mockResolvedValueOnce(profile)
  render(<SessionProfileEditor section="environment" onClose={vi.fn()} onSuccess={onSuccess} editingProfile={profile} />)
  fireEvent.click(screen.getByRole('button', { name: '環境変数 PI_MODEL を削除' }))
  fireEvent.click(screen.getByRole('button', { name: '保存' }))
  await screen.findByText(/削除した環境変数が保存結果に残っています/)
  expect(onSuccess).not.toHaveBeenCalled()
  expect(screen.queryByDisplayValue('PI_MODEL')).not.toBeInTheDocument()
  expect(screen.getByDisplayValue('KEEP')).toBeInTheDocument()
  const config = mocks.update.mock.calls[0][1].config
  expect(config.remove_environment_keys).toEqual(['PI_MODEL'])
  expect(config.secret_bindings).toEqual([])
  expect(config.environment_keys).toBeUndefined()
})
