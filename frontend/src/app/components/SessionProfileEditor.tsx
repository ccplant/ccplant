'use client'

import { SecretBindingEditor } from '@/components/settings/SecretKeyPicker'
import { ArrowLeft, PanelLeft, X, Settings, KeyRound, Bot, Server, Terminal, Tags, Shield, Container, Clock, Files, LockKeyhole, Sparkles, History } from 'lucide-react'
import { Alert, StatusPill, actionClass } from '@/design-system'
import { SideNav } from '@/components/settings/ui/SideNav'
import { SettingsPageHeader } from '@/components/settings/ui/SettingsPageHeader'
import { usePathname, useSearchParams } from 'next/navigation'

import { useState, useEffect, useRef } from 'react'
import {
  SessionProfile,
  SessionProfileVersion,
  CreateSessionProfileRequest,
  UpdateSessionProfileRequest,
  SessionProfileParams,
  ProfileFile,
  ProfileRepository,
  SessionStateConfig,
  ACPCapabilityConfig,
} from '../../types/session_profile'
import { SandboxPolicy } from '../../types/sandbox_policy'
import { LogicalSessionPool } from '../../types/session_pool'
import { createAgentAPIProxyClientFromStorage } from '../../lib/agentapi-proxy-client'
import { useTeamScope } from '../../contexts/TeamScopeContext'
import { API_TOKEN_PERMISSIONS, API_TOKEN_PERMISSION_LABELS, type ApiTokenRole } from '../../types/api_token'
import type { SlackBot } from '../../types/slackbot'
import { ProfileSecretSelector } from './ProfileSecretSelector'
import type { SettingsSecret } from '../../types/settings'
import type { APIMCPServerConfig } from '../../types/settings'
import { MCPServerSettings } from '../../components/settings/MCPServerSettings'
import { SkillSettings } from '../../components/settings/SkillSettings'
import { validateStorageAttachments } from './StorageAttachmentEditor'
import type { StorageAttachment } from '../../types/storage'
import type { GitHubIdentity } from '../../types/github-connection'
import ProfileStorageSettings from './ProfileStorageSettings'
import SandboxPolicySettingsPanel from './SandboxPolicySettingsPanel'

interface SessionProfileEditorProps {
  onClose: () => void
  onSuccess: (savedProfile?: SessionProfile) => void
  editingProfile?: SessionProfile | null
  section?: string
  createScope?: { scope: 'user' | 'team'; team_id?: string }
}

const acpCapabilityOptions = [
  ['fs.readTextFile', 'テキストファイルの読み取り'],
  ['fs.writeTextFile', 'テキストファイルの書き込み'],
  ['auth.gateway', 'ゲートウェイ認証'],
  ['subagents', 'サブエージェント'],
  ['elicitation.form', 'フォームでの入力依頼'],
  ['elicitation.url', 'URL での入力依頼'],
  ['plan', 'プランの差分更新'],
  ['session.cursors', 'カーソルからの再開'],
  ['session.compaction', 'コンテキストの圧縮'],
  ['session.notices', 'セッション通知'],
  ['session.configOptions.boolean', 'オン・オフの設定項目'],
  ['terminal_output_delta', '端末出力の差分'],
  ['asyncTasks', '非同期タスク'],
  ['recommendedValue', '推奨値'],
  ['sessionFailure', 'セッション失敗通知'],
  ['diffPatch', '差分パッチ'],
  ['agentFileChangeReport', 'ファイル変更レポート'],
  ['customInstructions', '追加の指示'],
  ['nativeSubagentSessions', 'AIR サブエージェント'],
  ['backgroundSubagents', 'バックグラウンドのサブエージェント（Claude）'],
] as const

const acpCapabilityDefaults = {
  interactive: ['elicitation.form', 'elicitation.url'],
  autonomous: [],
}

const acpLaunchModes = [
  ['interactive', 'インタラクティブ起動'],
  ['autonomous', '自律起動'],
] as const

const profileSections = [
  { slug: 'basic', label: '基本情報', icon: Settings, group: '' },
  { slug: 'inheritance', label: 'ベース設定', icon: Settings, group: '' },
  { slug: 'authentication', label: '認証・API 接続', icon: KeyRound, group: 'AI とエージェント' },
  { slug: 'agent', label: 'エージェント', icon: Bot, group: 'AI とエージェント' },
  { slug: 'system-prompt', label: 'システムプロンプト', icon: Bot, group: 'AI とエージェント' },
  { slug: 'models', label: 'モデル', icon: Bot, group: 'AI とエージェント' },
  { slug: 'mcp', label: 'MCP サーバー', icon: Server, group: 'セッション環境' },
  { slug: 'skills', label: 'Skills', icon: Sparkles, group: 'セッション環境' },
  { slug: 'environment', label: '環境変数', icon: Terminal, group: 'セッション環境' },
  { slug: 'secrets', label: 'シークレット', icon: LockKeyhole, group: 'セッション環境' },
  { slug: 'files', label: 'セッションファイル', icon: Files, group: 'セッション環境' },
  { slug: 'storages', label: 'Storage', icon: Files, group: 'セッション環境' },
  { slug: 'tags', label: 'タグ', icon: Tags, group: 'セッション環境' },
  { slug: 'pool', label: 'プール', icon: Server, group: '実行基盤' },
  { slug: 'runtime', label: 'ランタイム', icon: Terminal, group: '実行基盤' },
  { slug: 'sandbox', label: 'ネットワーク制限', icon: Shield, group: '実行基盤' },
  { slug: 'docker', label: 'Docker', icon: Container, group: '実行基盤' },
  { slug: 'lifecycle', label: '自動削除', icon: Clock, group: '実行基盤' },
  { slug: 'history', label: 'バージョン履歴', icon: History, group: '管理' },
]

const MIGRATE_COMPATIBLE_API_SECRET = 'migrate-saved-connection'
const SLACK_BOT_SECRET_TAG = 'slack-bot-token'
const SLACK_SECRET_PREFIX = 'secret:'
const COMPATIBLE_API_SECRET_TAG = 'compatible-api-settings'
const compatibleAPILabels = { codex: 'Codex', claude: 'Claude Code', pi: 'Pi' }
const compatibleAPIDefaultPaths = { codex: '/responses', claude: '/v1/messages', pi: '/chat/completions' }
type CompatibleAPIProvider = keyof typeof compatibleAPILabels

type KeyValuePair = { key: string; value: string }

function editableEnvironmentKeys(config: SessionProfile['config']) {
  const keys = [...new Set([
    ...Object.keys(config?.environment ?? {}),
    ...(config?.environment_keys ?? []),
    ...(config?.secret_bindings ?? []).filter(binding => binding.kind === 'env').map(binding => binding.name),
  ])]
  return keys.filter(key => key !== 'CODEX_MODEL' && key !== 'ANTHROPIC_MODEL')
}

type DefaultModelTarget = 'codex:all' | 'codex:auth_json' | 'codex:openai_compatible' | 'claude:all' | 'claude:oauth' | 'claude:bedrock' | 'claude:anthropic_compatible'

const DEFAULT_MODEL_TARGETS = [
  { value: 'codex:all', label: 'Codex / 全認証方式' },
  { value: 'codex:auth_json', label: 'Codex / auth.json' },
  { value: 'codex:openai_compatible', label: 'Codex / OpenAI 互換 API' },
  { value: 'claude:all', label: 'Claude / 全認証方式' },
  { value: 'claude:oauth', label: 'Claude / OAuth' },
  { value: 'claude:bedrock', label: 'Claude / Bedrock' },
  { value: 'claude:anthropic_compatible', label: 'Claude / Anthropic 互換 API' },
] as const satisfies ReadonlyArray<{ value: DefaultModelTarget; label: string }>

const SUPPORTED_AGENT_TYPES = new Set(['auto', 'claude-legacy', 'claude-acp', 'codex-acp', 'pi', 'cursor', 'antigravity'])

const normalizeAgentType = (value?: string): string => {
  return value && SUPPORTED_AGENT_TYPES.has(value) ? value : ''
}

export default function SessionProfileEditor({
  onClose,
  onSuccess,
  editingProfile,
  section = 'basic',
  createScope,
}: SessionProfileEditorProps) {
  const pathname = usePathname()
  const searchParams = useSearchParams()
  const { getScopeParams, availableTeams = [] } = useTeamScope()

  // Basic fields
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [isDefault, setIsDefault] = useState(false)
  const [repositorySelector, setRepositorySelector] = useState('')
  const [otherSelectorTags, setOtherSelectorTags] = useState<Record<string, string>>({})

  // Config fields
  const [envPairs, setEnvPairs] = useState<KeyValuePair[]>([{ key: '', value: '' }])
  const [tagPairs, setTagPairs] = useState<KeyValuePair[]>([{ key: '', value: '' }])
  const [pool, setPool] = useState('')
  const [availablePools, setAvailablePools] = useState<LogicalSessionPool[]>([])
  const [agentType, setAgentType] = useState('')
  const [codexModel, setCodexModel] = useState('')
  const [claudeModel, setClaudeModel] = useState('')
  const [codexDefaultModels, setCodexDefaultModels] = useState<NonNullable<SessionProfileParams['codex_default_models']>>({})
  const [claudeDefaultModels, setClaudeDefaultModels] = useState<NonNullable<SessionProfileParams['claude_default_models']>>({})
  const [piDefaultModel, setPiDefaultModel] = useState('')
  const [defaultModelTarget, setDefaultModelTarget] = useState<DefaultModelTarget>('codex:all')
  const [modelOptions, setModelOptions] = useState('')
  const [profileFiles, setProfileFiles] = useState<ProfileFile[]>([])
  const [profileRepositories, setProfileRepositories] = useState<ProfileRepository[]>([])
  const [storages, setStorages] = useState<StorageAttachment[]>([])
  const [acpCapabilities, setACPCapabilities] = useState<ACPCapabilityConfig>({})
  const [sessionState, setSessionState] = useState<SessionStateConfig>({ enabled: false, components: ['agent_state'], agents: ['claude'] })
  const [mcpServers, setMcpServers] = useState<Record<string, APIMCPServerConfig>>({})
  const [sourceProfileId, setSourceProfileId] = useState('')
  const [availableProfiles, setAvailableProfiles] = useState<SessionProfile[]>([])
  const [bindings, setBindings] = useState<import('@/types/settings').SecretBinding[]>([])
  const [availableSecrets, setAvailableSecrets] = useState<SettingsSecret[]>([])
  const secretDialog = useRef<HTMLDialogElement>(null)
  const [secretKind, setSecretKind] = useState<'compatible' | 'slack'>('compatible')
  const [secretDraft, setSecretDraft] = useState<Record<string, string>>({})
  const [secretError, setSecretError] = useState('')
  const [creatingSecret, setCreatingSecret] = useState(false)
  const [createdSecretName, setCreatedSecretName] = useState('')
  const [piCompatibleAPI, setPiCompatibleAPI] = useState(false)
  const [compatibleAPISecretIds, setCompatibleAPISecretIds] = useState<Partial<Record<CompatibleAPIProvider, string>>>({})
  const [migrationSecretNames, setMigrationSecretNames] = useState<Partial<Record<CompatibleAPIProvider, string>>>({})
  const [secretKeys, setSecretKeys] = useState<Record<string, string[]>>({})
  const [selectedSecretIds, setSelectedSecretIds] = useState<string[]>([])
  const [skills, setSkills] = useState<string[]>([])
  const [piPackages, setPiPackages] = useState('')
  const [commandWrapperTemplate, setCommandWrapperTemplate] = useState('')
  const [systemPrompt, setSystemPrompt] = useState('')
  const [systemPromptMode, setSystemPromptMode] = useState<'override' | 'append'>('override')
  const [policyYaml, setPolicyYaml] = useState('')
  const [authorizedTeamIds, setAuthorizedTeamIds] = useState('')
  const [apiTokenRoles, setApiTokenRoles] = useState<string[]>([])
  const [availableAPIRoles, setAvailableAPIRoles] = useState<ApiTokenRole[]>([])
  const [apiRoleLoadError, setApiRoleLoadError] = useState(false)
  const [apiRoleSearch, setApiRoleSearch] = useState('')
  const [permissionSearch, setPermissionSearch] = useState('')
  const [slackCredential, setSlackCredential] = useState('')
  const [slackBots, setSlackBots] = useState<SlackBot[]>([])
  const [slackChannels, setSlackChannels] = useState('')
  const [slackWebAPI, setSlackWebAPI] = useState(false)
  const [githubRepositories, setGitHubRepositories] = useState('')
  const [linkedConnections, setLinkedConnections] = useState<GitHubIdentity[]>([])
  const [connectionId, setConnectionId] = useState('')
  const [versions, setVersions] = useState<SessionProfileVersion[]>([])
  const [versionsLoading, setVersionsLoading] = useState(false)
  const [rollbackVersion, setRollbackVersion] = useState<number | null>(null)

  // Docker / DinD fields
  const [dockerEnabled, setDockerEnabled] = useState(false)
  const [dockerRegistries, setDockerRegistries] = useState<Array<{ server: string; username: string; password: string; secretName: string; insecure: boolean }>>([])

  // Network sandbox fields. Profiles always run with sandbox enabled; no selected
  // policy means count mode so traffic is recorded but not blocked.
  const [sandboxPolicyId, setSandboxPolicyId] = useState('')
  const [sandboxPolicies, setSandboxPolicies] = useState<SandboxPolicy[]>([])
  const [sandboxEditor, setSandboxEditor] = useState<{ policy?: SandboxPolicy } | null>(null)
  const sandboxDialogRef = useRef<HTMLDialogElement>(null)

  // Session TTL
  const [sessionTTL, setSessionTTL] = useState('')
  const [unsyncedFilePaths, setUnsyncedFilePaths] = useState('')
  const [settingsTeamId, setSettingsTeamId] = useState('')
  const [codexAuthMode, setCodexAuthMode] = useState<SessionProfileParams['codex_auth_mode'] | ''>('')
  const [claudeAuthMode, setClaudeAuthMode] = useState<SessionProfileParams['claude_auth_mode'] | ''>('')

  const addDockerRegistry = () => setDockerRegistries(prev => [...prev, { server: '', username: '', password: '', secretName: '', insecure: false }])
  const removeDockerRegistry = (index: number) => { setDirty(true); setDockerRegistries(prev => prev.filter((_, i) => i !== index)) }
  const updateDockerRegistry = (index: number, field: string, value: string | boolean) =>
    setDockerRegistries(prev => prev.map((r, i) => i === index ? { ...r, [field]: value } : r))

  // UI state
  const [isSubmitting, setIsSubmitting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [dirty, setDirty] = useState(false)
  const [resetKey, setResetKey] = useState(0)
  const [drawerOpen, setDrawerOpen] = useState(false)
  const dirtyRef = useRef(false)
  dirtyRef.current = dirty

  const isEditing = !!editingProfile
  const currentScope = editingProfile ?? createScope ?? getScopeParams()
  const scope = currentScope.scope
  const teamId = currentScope.team_id
  const storageScope = scope ? { scope, team_id: teamId } : getScopeParams()
  const selectedSandboxPolicy = sandboxPolicies.find(policy => policy.id === sandboxPolicyId)

  useEffect(() => {
    if (sandboxEditor) sandboxDialogRef.current?.showModal()
  }, [sandboxEditor])

  useEffect(() => {
    const fetchConfigOptions = async () => {
      const client = createAgentAPIProxyClientFromStorage()
      try {
        const response = await client.getSandboxPolicies(scope ? { scope, ...(teamId ? { team_id: teamId } : {}) } : getScopeParams())
        setSandboxPolicies(response.sandbox_policies || [])
      } catch {
        setSandboxPolicies([])
      }
      try {
        setAvailablePools(await client.getAvailableSessionPools(scope === 'team' ? teamId : undefined))
      } catch {
        setAvailablePools([])
      }
      try {
        const response = await client.getSessionProfiles(
          scope ? { scope, ...(teamId ? { team_id: teamId } : {}), ...(scope === 'user' ? { include_available_team_profiles: true } : {}) } : getScopeParams(),
        )
        setAvailableProfiles(response.session_profiles || [])
      } catch {
        setAvailableProfiles([])
      }
    }
    fetchConfigOptions()
  }, [getScopeParams, scope, teamId])

  useEffect(() => {
    if (!editingProfile) {
      setVersions([])
      return
    }
    let cancelled = false
    setVersionsLoading(true)
    createAgentAPIProxyClientFromStorage().getSessionProfileVersions(editingProfile.id)
      .then(result => { if (!cancelled) setVersions(result.versions) })
      .catch(() => { if (!cancelled) setVersions([]) })
      .finally(() => { if (!cancelled) setVersionsLoading(false) })
    return () => { cancelled = true }
  }, [editingProfile])

  const handleRollback = async (version: number) => {
    if (!editingProfile || !window.confirm(`v${version} の内容を新しい最新版として復元しますか？`)) return
    setRollbackVersion(version)
    setError(null)
    try {
      const rolled = await createAgentAPIProxyClientFromStorage().rollbackSessionProfile(editingProfile.id, version)
      setDirty(false)
      onSuccess(rolled)
    } catch (rollbackError) {
      setError(rollbackError instanceof Error ? rollbackError.message : 'ロールバックに失敗しました')
    } finally {
      setRollbackVersion(null)
    }
  }

  useEffect(() => {
    let active = true
    setAvailableSecrets([])
    const loadSecrets = async () => {
      try {
        const client = createAgentAPIProxyClientFromStorage()
        const owner = settingsTeamId || (scope === 'team' ? teamId : (await client.getUserInfo()).principal_id)
        if (!owner || !active) return
        const secrets = await client.listSettingsSecrets(owner)
        if (active) setAvailableSecrets(current => [
          ...secrets,
          ...current.filter(secret => !secrets.some(listed => listed.id === secret.id)),
        ])
      } catch { /* Settings owner is unavailable. */ }
    }
    void loadSecrets()
    return () => { active = false }
  }, [scope, teamId, settingsTeamId, editingProfile?.version])

  useEffect(() => {
    if (section !== 'authentication') return
    let active = true
    setSlackBots([])
    const loadBots = async () => {
      const client = createAgentAPIProxyClientFromStorage()
      if (scope === 'team' && !teamId) return
      const params = scope === 'team' ? { scope, team_id: teamId } : {}
      const result = await client.getSlackBots({ ...params, status: 'active' })
      if (active) setSlackBots(result.slackbots)
    }
    void loadBots().catch(() => { if (active) setSlackBots([]) })
    return () => { active = false }
  }, [scope, teamId, section])

  // Initialize form when editing
  useEffect(() => {
    if (editingProfile) {
      setName(editingProfile.name)
      setDescription(editingProfile.description ?? '')
      setIsDefault(editingProfile.is_default ?? false)
      const selectorEntries = Object.entries(editingProfile.selector_tags ?? {})
      setRepositorySelector((editingProfile.selector_repositories?.length
        ? editingProfile.selector_repositories
        : [selectorEntries.find(([key]) => key === 'repository' || key === 'repo')?.[1]].filter(Boolean)
      ).join('\n'))
      setOtherSelectorTags(Object.fromEntries(selectorEntries.filter(([key]) => key !== 'repository' && key !== 'repo')))

      const cfg = editingProfile.config
      setPool(cfg?.pool || cfg?.params?.pool || '')
      setAgentType(normalizeAgentType(cfg?.params?.agent_type))
      setCodexModel(cfg?.environment?.CODEX_MODEL ?? '')
      setClaudeModel(cfg?.environment?.ANTHROPIC_MODEL ?? '')
      setCodexDefaultModels(cfg?.params?.codex_default_models ?? {})
      setClaudeDefaultModels(cfg?.params?.claude_default_models ?? {})
      setPiDefaultModel(cfg?.params?.pi_default_model ?? '')
      const configuredTarget = DEFAULT_MODEL_TARGETS.find(({ value }) => {
        const [agent, mode] = value.split(':')
        if (mode === 'all') return agent === 'codex' ? Boolean(cfg?.environment?.CODEX_MODEL) : Boolean(cfg?.environment?.ANTHROPIC_MODEL)
        return agent === 'codex'
          ? Boolean(cfg?.params?.codex_default_models?.[mode as keyof NonNullable<SessionProfileParams['codex_default_models']>])
          : Boolean(cfg?.params?.claude_default_models?.[mode as keyof NonNullable<SessionProfileParams['claude_default_models']>])
      })
      setDefaultModelTarget(configuredTarget?.value ?? 'codex:all')
      setModelOptions((cfg?.params?.model_options ?? []).join('\n'))
      setMcpServers(cfg?.mcp_servers ?? {})
      setSourceProfileId(cfg?.source_session_profile_id ?? '')
      setBindings([])
      setSelectedSecretIds(cfg?.secret_ids ?? [])
      setSecretKeys(cfg?.secret_keys ?? {})
      const sharedSecret = cfg?.compatible_api_secret_id
      setCompatibleAPISecretIds(sharedSecret
        ? { codex: sharedSecret, claude: sharedSecret, pi: sharedSecret }
        : cfg?.compatible_api_secret_ids ?? {})
      setCreatedSecretName('')
      setMigrationSecretNames({})
      setPiCompatibleAPI(Boolean(sharedSecret || cfg?.compatible_api_secret_ids?.pi || cfg?.pi_connection))
      setSkills(cfg?.skills ?? [])
      setPiPackages((cfg?.pi_packages ?? []).join('\n'))
      setCommandWrapperTemplate(cfg?.command_wrapper_template ?? '')
      setSystemPrompt(cfg?.system_prompt ?? '')
      setSystemPromptMode(cfg?.system_prompt_mode ?? 'override')
      setPolicyYaml(cfg?.policy_yaml ?? '')
      setAuthorizedTeamIds((cfg?.authorized_team_ids ?? []).join('\n'))
      setApiTokenRoles(cfg?.api_token_roles ?? [])
      setSlackCredential(cfg?.slack_posting?.secret_id
        ? SLACK_SECRET_PREFIX + cfg.slack_posting.secret_id
        : cfg?.slack_posting ? cfg.slack_posting.slackbot_id || 'default' : '')
      setSlackWebAPI(cfg?.slack_posting?.allow_web_api ?? false)
      setSlackChannels((cfg?.slack_posting?.allowed_channel_ids ?? []).join('\n'))
      setGitHubRepositories((cfg?.github_repositories ?? []).join('\n'))
      setConnectionId(cfg?.params?.connection_id ?? '')

      const environmentPairs = editableEnvironmentKeys(cfg).map(key => ({
        key,
        value: cfg?.environment?.[key] ?? '',
      }))
      setEnvPairs(environmentPairs.length ? environmentPairs : [{ key: '', value: '' }])

      if (cfg?.tags && Object.keys(cfg.tags).length > 0) {
        setTagPairs(Object.entries(cfg.tags).map(([key, value]) => ({ key, value })))
      } else {
        setTagPairs([{ key: '', value: '' }])
      }


      // Initialize docker from profile params
      const docker = cfg?.params?.docker
      if (docker) {
        setDockerEnabled(docker.enabled)
        setDockerRegistries((docker.registries ?? []).map(r => ({
          server: r.server ?? '',
          username: r.username ?? '',
          password: r.password ?? '',
          secretName: r.secret_name ?? '',
          insecure: r.insecure ?? false,
        })))
      } else {
        setDockerEnabled(false)
        setDockerRegistries([])
      }

      // Initialize network sandbox from profile params and legacy top-level policy ID
      const sandbox = cfg?.params?.sandbox
      const policyId = sandbox?.policy_id ?? cfg?.sandbox_policy_id ?? ''
      setSandboxPolicyId(policyId)

      // Initialize session_ttl from profile config
      const ttl = cfg?.session_ttl ?? cfg?.params?.session_ttl ?? ''
      setSessionTTL(ttl)

      const paths = cfg?.unsynced_file_paths ?? cfg?.params?.unsynced_file_paths ?? []
      setUnsyncedFilePaths(paths.join('\n'))
      setProfileFiles(cfg?.files ?? [])
      setProfileRepositories(cfg?.repositories ?? [])
      setStorages(cfg?.params?.storages ?? [])
      setACPCapabilities(cfg?.acp_capabilities ?? {})
      setSessionState(cfg?.session_state ?? { enabled: false, components: ['agent_state'], agents: ['claude'] })

      setSettingsTeamId(cfg?.settings_team_id ?? '')
      setCodexAuthMode(sharedSecret || cfg?.compatible_api_secret_ids?.codex ? 'openai_compatible' : cfg?.params?.codex_auth_mode ?? '')
      setClaudeAuthMode(sharedSecret || cfg?.compatible_api_secret_ids?.claude ? 'anthropic_compatible' : cfg?.params?.claude_auth_mode ?? '')
    } else {
      // Reset form
      setName('')
      setDescription('')
      setIsDefault(false)
      setRepositorySelector('')
      setOtherSelectorTags({})
      setEnvPairs([{ key: '', value: '' }])
      setTagPairs([{ key: '', value: '' }])
      setPool('')
      setAgentType('')
      setCodexModel('')
      setClaudeModel('')
      setCodexDefaultModels({})
      setClaudeDefaultModels({})
      setPiDefaultModel('')
      setDefaultModelTarget('codex:all')
      setModelOptions('')
      setMcpServers({})
      setSourceProfileId('')
      setSelectedSecretIds([])
      setSecretKeys({})
      setCompatibleAPISecretIds({})
      setMigrationSecretNames({})
      setCreatedSecretName('')
      setPiCompatibleAPI(false)
      setSkills([])
      setPiPackages('')
      setCommandWrapperTemplate('')
      setSystemPrompt('')
      setSystemPromptMode('override')
      setPolicyYaml('')
      setAuthorizedTeamIds('')
      setApiTokenRoles([])
      setSlackCredential('')
      setSlackChannels('')
      setSlackWebAPI(false)
      setAvailableProfiles([])
      setDockerEnabled(false)
      setDockerRegistries([])
      setSandboxPolicyId('')
      setSessionTTL('')
      setUnsyncedFilePaths('')
      setProfileFiles([])
      setProfileRepositories([])
      setStorages([])
      setACPCapabilities({})
      setSessionState({ enabled: false, components: ['agent_state'], agents: ['claude'] })
      setSettingsTeamId(createScope?.scope === 'team' ? createScope.team_id ?? '' : '')
      setCodexAuthMode('')
      setClaudeAuthMode('')
      setConnectionId('')
    }
    setError(null)
    setDirty(false)
  }, [editingProfile, resetKey, createScope?.scope, createScope?.team_id])

  useEffect(() => {
    createAgentAPIProxyClientFromStorage().listGitHubIdentities()
      .then(result => setLinkedConnections(result.identities))
      .catch(() => setLinkedConnections([]))
  }, [])

  useEffect(() => { setDrawerOpen(false) }, [section])
  useEffect(() => {
    const beforeUnload = (event: BeforeUnloadEvent) => {
      if (dirtyRef.current) { event.preventDefault(); event.returnValue = '' }
    }
    window.addEventListener('beforeunload', beforeUnload)
    return () => window.removeEventListener('beforeunload', beforeUnload)
  }, [])

  // Key-value pair helpers
  const updatePair = (
    pairs: KeyValuePair[],
    setPairs: React.Dispatch<React.SetStateAction<KeyValuePair[]>>,
    index: number,
    field: 'key' | 'value',
    val: string
  ) => {
    const next = [...pairs]
    next[index] = { ...next[index], [field]: val }
    setDirty(true)
    setPairs(next)
  }

  const addPair = (setPairs: React.Dispatch<React.SetStateAction<KeyValuePair[]>>) => {
    setDirty(true)
    setPairs((prev) => [...prev, { key: '', value: '' }])
  }

  const removePair = (
    pairs: KeyValuePair[],
    setPairs: React.Dispatch<React.SetStateAction<KeyValuePair[]>>,
    index: number
  ) => {
    setDirty(true)
    if (pairs.length === 1) {
      setPairs([{ key: '', value: '' }])
    } else {
      setDirty(true)
    setPairs((prev) => prev.filter((_, i) => i !== index))
    }
  }

  const pairsToRecord = (pairs: KeyValuePair[]): Record<string, string> => {
    const record: Record<string, string> = {}
    pairs.forEach(({ key, value }) => {
      if (key.trim() && value) record[key.trim()] = value
    })
    return record
  }

  const updateProfileFile = (index: number, field: keyof ProfileFile, value: string) => {
    setDirty(true)
    setProfileFiles(prev => prev.map((file, i) => (i === index ? { ...file, [field]: value } : file)))
  }

  const addProfileFile = () => {
    setDirty(true)
    setProfileFiles(prev => [...prev, { path: '', content: '', permissions: '0600' }])
  }

  const removeProfileFile = (index: number) => {
    setDirty(true)
    setProfileFiles(prev => prev.filter((_, i) => i !== index))
  }

  const updateProfileRepository = (index: number, field: keyof ProfileRepository, value: string) => {
    setDirty(true)
    setProfileRepositories(current => current.map((repository, i) => i === index ? { ...repository, [field]: value } : repository))
  }

  const addProfileRepository = () => {
    setDirty(true)
    setProfileRepositories(current => [...current, { repository: '', path: '', branch: '' }])
  }

  const removeProfileRepository = (index: number) => {
    setDirty(true)
    setProfileRepositories(current => current.filter((_, i) => i !== index))
  }

  const createProfileSecret = async (event: React.FormEvent) => {
    event.preventDefault()
    if (creatingSecret) return
    setCreatingSecret(true)
    setSecretError('')
    try {
      const isSlack = secretKind === 'slack'
      const token = secretDraft.bot_token?.trim() ?? ''
      if (isSlack && !/^(xoxb-|xoxe\.xoxb-).+/.test(token)) {
        throw new Error('Slack Bot User OAuth Token を入力してください')
      }
      const values = isSlack ? { bot_token: token } : compatibleAPISecretValues(secretDraft)
      const client = createAgentAPIProxyClientFromStorage()
      const owner = settingsTeamId || (scope === 'team' ? teamId : (await client.getUserInfo()).principal_id)
      if (!owner) throw new Error('シークレットの保存先を確認できませんでした')
      const secret = await client.createSettingsSecret(owner, {
        name: secretDraft.name?.trim() || (isSlack ? 'Slackbot' : '互換 API'),
        tags: [isSlack ? SLACK_BOT_SECRET_TAG : COMPATIBLE_API_SECRET_TAG],
        values,
      })
      setAvailableSecrets(secrets => [...secrets.filter(item => item.id !== secret.id), secret])
      if (isSlack) {
        setSlackCredential(SLACK_SECRET_PREFIX + secret.id)
        setSlackWebAPI(false)
        setDirty(true)
      } else {
        setCreatedSecretName(secret.name)
      }
      secretDialog.current?.close()
    } catch (error) {
      setSecretError(error instanceof Error ? error.message : 'シークレットの作成に失敗しました')
    } finally {
      setCreatingSecret(false)
    }
  }

  const legacyConfig = editingProfile?.config
  const hasSecretReference = (agent: CompatibleAPIProvider) =>
    Boolean(legacyConfig?.compatible_api_secret_id || legacyConfig?.compatible_api_secret_ids?.[agent])
  const canKeepLegacyConnection = (agent: CompatibleAPIProvider) => {
    if (hasSecretReference(agent)) return false
    switch (agent) {
      case 'codex': return legacyConfig?.params?.codex_auth_mode === 'openai_compatible'
      case 'claude': return legacyConfig?.params?.claude_auth_mode === 'anthropic_compatible'
      case 'pi': return Boolean(legacyConfig?.pi_connection)
    }
  }
  const canMigrateLegacyConnection = (agent: CompatibleAPIProvider) => {
    if (!legacyConfig || hasSecretReference(agent) || (settingsTeamId && settingsTeamId !== teamId)) return false
    const connection = legacyConfig[`${agent}_connection`]
    return Boolean(connection?.has_api_key && connection.authentication === 'api_key')
  }

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    setError(null)

    if (!name.trim()) {
      setError('基本情報で名前を入力してください')
      return
    }

    const selectorRepositories = repositorySelector.split('\n').map(value => value.trim()).filter(Boolean)
    if (selectorRepositories.some(repository => !/^[^/\s]+\/[^/\s]+$/.test(repository))) {
      setError('リポジトリ自動選択は org/repo 形式で入力してください')
      return
    }

    const wrapper = commandWrapperTemplate.trim()
    if (wrapper && (wrapper.match(/{{\s*\.Command\s*}}/g)?.length ?? 0) !== 1) {
      setError('コマンドラッパーには {{ .Command }} を1回だけ指定してください')
      return
    }

    setIsSubmitting(true)
    try {
      const client = createAgentAPIProxyClientFromStorage()

      const environment = {
        ...pairsToRecord(envPairs),
        ...(codexModel.trim() ? { CODEX_MODEL: codexModel.trim() } : {}),
        ...(claudeModel.trim() ? { ANTHROPIC_MODEL: claudeModel.trim() } : {}),
      }
      const retainedKeys = new Set(envPairs.map(pair => pair.key.trim()))
      const removedKeys = editableEnvironmentKeys(editingProfile?.config).filter(key => !retainedKeys.has(key))
      const tags = pairsToRecord(tagPairs)
      const selectorTags = { ...otherSelectorTags }
      const parsedUnsyncedFilePaths = unsyncedFilePaths
        .split('\n')
        .map(path => path.trim())
        .filter(Boolean)
      const parsedProfileFiles = profileFiles
        .map(file => {
          const parsed = { ...file, path: file.path.trim(), permissions: file.permissions?.trim() }
          delete parsed.has_content
          return parsed
        })
        .filter(file => file.path)
	  const parsedProfileRepositories = profileRepositories
	    .map(repository => ({ repository: repository.repository.trim(), path: repository.path.trim(), branch: repository.branch?.trim() }))
	    .filter(repository => repository.repository || repository.path)
	  if (parsedProfileRepositories.some(repository => !/^[^/\s]+\/[^/\s]+$/.test(repository.repository))) throw new Error('事前配置リポジトリは owner/repository 形式で入力してください')
	  if (parsedProfileRepositories.some(repository => !repository.path.startsWith('/'))) throw new Error('事前配置リポジトリの配置先は絶対パスで入力してください')

      // Build docker config if enabled
      let dockerConfig: { enabled: boolean; registries?: { server?: string; username?: string; password?: string; secret_name?: string; insecure?: boolean }[] } | undefined
      if (dockerEnabled) {
        const regs = dockerRegistries
          .filter(r => r.server || r.username || r.secretName)
          .map(r => ({
            ...(r.server ? { server: r.server } : {}),
            ...(r.secretName ? { secret_name: r.secretName } : {}),
            ...(r.username && !r.secretName ? { username: r.username, password: r.password } : {}),
            ...(r.insecure ? { insecure: true } : {}),
          }))
        dockerConfig = { enabled: true, ...(regs.length > 0 ? { registries: regs } : {}) }
      }

      const sandboxConfig = {
        enabled: true,
        ...(sandboxPolicyId ? { policy_id: sandboxPolicyId } : {}),
        ...(!sandboxPolicyId ? { count_mode: true } : {}),
      }

      // Build params if any param is set
      // Preserve fields managed through the API that are not exposed in this editor.
      const extraParams = { ...editingProfile?.config?.params }
      delete extraParams.storages
      const storageError = validateStorageAttachments(storages)
      if (storageError) throw new Error(storageError)
      if (sessionState.enabled) {
        if (!sessionState.storage_id) throw new Error('セッション情報の保存先Storageを選択してください')
        if (!sessionState.components?.length) throw new Error('保持するセッション情報を選択してください')
        if (sessionState.components.includes('agent_state') && !sessionState.agents?.length) throw new Error('対象エージェントを選択してください')
        const fixedAgent = agentType.includes('codex') ? 'codex' : agentType.includes('claude') ? 'claude' : ''
        if (sessionState.components.includes('agent_state') && sessionState.agents?.includes('codex')) throw new Error('Codexのセッション情報はStorageへ保存できません')
        if (fixedAgent === 'claude' && sessionState.components.includes('agent_state') && !sessionState.agents?.includes('claude')) throw new Error('Profileのエージェントを保持対象に選択してください')
      }
      for (const key of ['pool', 'agent_type', 'model', 'model_options', 'sandbox', 'docker', 'connection_id', 'codex_auth_mode', 'claude_auth_mode', 'codex_default_models', 'claude_default_models', 'pi_default_model', 'session_ttl', 'unsynced_file_paths'] as const) delete extraParams[key]
      const parsedModelOptions = modelOptions.split('\n').map(line => line.trim()).filter(Boolean)
      const trimmedModels = <T extends Record<string, string | undefined>>(models: T) => Object.fromEntries(
        Object.entries(models).map(([mode, model]) => [mode, model?.trim()]).filter((entry): entry is [string, string] => Boolean(entry[1])),
      )
      const parsedCodexDefaultModels = trimmedModels(codexDefaultModels)
      const parsedClaudeDefaultModels = trimmedModels(claudeDefaultModels)
      const params = {
        ...extraParams,
        storages: storages.map(storage => ({ ...storage, mount_path: storage.mount_path.trim() })),
        ...(agentType.trim() ? { agent_type: agentType.trim() } : {}),
        ...(connectionId ? { connection_id: connectionId } : {}),
        ...(parsedModelOptions.length > 0 ? { model_options: parsedModelOptions } : {}),
        sandbox: sandboxConfig,
        ...(dockerConfig ? { docker: dockerConfig } : {}),
        ...(codexAuthMode ? { codex_auth_mode: codexAuthMode } : {}),
        ...(claudeAuthMode ? { claude_auth_mode: claudeAuthMode } : {}),
        ...(Object.keys(parsedCodexDefaultModels).length > 0 ? { codex_default_models: parsedCodexDefaultModels } : {}),
        ...(Object.keys(parsedClaudeDefaultModels).length > 0 ? { claude_default_models: parsedClaudeDefaultModels } : {}),
        ...(piDefaultModel.trim() ? { pi_default_model: piDefaultModel.trim() } : {}),
      }

      const extraConfig = { ...editingProfile?.config }
      const parsedPiPackages = piPackages.split('\n').map(value => value.trim()).filter(Boolean)
      for (const key of ['secret_bindings', 'settings_team_id', 'compatible_api_secret_id', 'compatible_api_secret_ids', 'codex_connection', 'claude_connection', 'pi_connection', 'environment', 'environment_keys', 'remove_environment_keys', 'tags', 'pool', 'mcp_servers', 'params', 'sandbox_policy_id', 'session_ttl', 'unsynced_file_paths', 'source_session_profile_id', 'secret_ids', 'secret_keys', 'authorized_team_ids', 'api_token_roles', 'github_repositories', 'slack_posting', 'skills', 'pi_packages', 'files', 'repositories', 'command_wrapper_template', 'system_prompt', 'system_prompt_mode', 'session_state', 'acp_capabilities', 'policy_yaml'] as const) delete extraConfig[key]
      const allowedSlackChannels = slackChannels.split('\n').map(value => value.trim()).filter(Boolean)
      const allowSlackWebAPI = slackWebAPI && slackCredential.startsWith(SLACK_SECRET_PREFIX)
      const parsedGitHubRepositories = githubRepositories.split('\n').map(value => value.trim()).filter(Boolean)
      const parsedAuthorizedTeamIds = authorizedTeamIds.split('\n').map(value => value.trim()).filter(Boolean)
      const compatibleSecrets: Partial<Record<CompatibleAPIProvider, string>> = {}
      const migrateCompatibleAPI: CompatibleAPIProvider[] = []
      const namedMigrations: Partial<Record<CompatibleAPIProvider, string>> = {}
      const enabledProviders = {
        codex: codexAuthMode === 'openai_compatible',
        claude: claudeAuthMode === 'anthropic_compatible',
        pi: piCompatibleAPI,
      } satisfies Record<CompatibleAPIProvider, boolean>
      for (const agent of Object.keys(enabledProviders) as CompatibleAPIProvider[]) {
        if (!enabledProviders[agent]) continue
        const id = compatibleAPISecretIds[agent]
        if (id === MIGRATE_COMPATIBLE_API_SECRET) {
          if (!canMigrateLegacyConnection(agent)) throw new Error('この接続は現在の設定スコープに移行できません')
          migrateCompatibleAPI.push(agent)
          const secretName = migrationSecretNames[agent]?.trim()
          if (secretName) namedMigrations[agent] = secretName
        } else if (id) {
          compatibleSecrets[agent] = id
        } else if (!canKeepLegacyConnection(agent)) {
          throw new Error(compatibleAPILabels[agent] + ' の互換 API シークレットを選択してください')
        }
      }
      const config = {
        ...extraConfig,
        ...(settingsTeamId ? { settings_team_id: settingsTeamId } : {}),
        secret_bindings: bindings,
        compatible_api_secret_ids: compatibleSecrets,
        ...(!piCompatibleAPI && editingProfile?.config?.pi_connection ? { pi_connection: null } : {}),
        ...(Object.keys(environment).length > 0 ? { environment } : {}),
        ...(removedKeys.length ? { remove_environment_keys: removedKeys } : {}),
        ...(Object.keys(tags).length > 0 ? { tags } : {}),
        ...(pool.trim() ? { pool: pool.trim() } : {}),
        ...(Object.keys(mcpServers).length > 0 ? { mcp_servers: mcpServers } : {}),
        params,
        ...(sandboxPolicyId ? { sandbox_policy_id: sandboxPolicyId } : {}),
        ...(sessionTTL.trim() ? { session_ttl: sessionTTL.trim() } : {}),
        ...(parsedUnsyncedFilePaths.length > 0 ? { unsynced_file_paths: parsedUnsyncedFilePaths } : {}),
        ...(sourceProfileId.trim() ? { source_session_profile_id: sourceProfileId.trim() } : {}),
        ...(Object.keys(secretKeys).length ? { secret_keys: secretKeys } : {}),
        ...(selectedSecretIds.length > 0 ? { secret_ids: selectedSecretIds } : {}),
        ...(parsedAuthorizedTeamIds.length > 0 ? { authorized_team_ids: parsedAuthorizedTeamIds } : {}),
        ...(JSON.stringify(apiTokenRoles) !== JSON.stringify(editingProfile?.config?.api_token_roles ?? []) ? { api_token_roles: apiTokenRoles } : {}),
        ...(slackCredential ? {
          slack_posting: {
            ...(slackCredential.startsWith(SLACK_SECRET_PREFIX)
              ? { secret_id: slackCredential.slice(SLACK_SECRET_PREFIX.length) }
              : { slackbot_id: slackCredential }),
            ...(allowSlackWebAPI ? { allow_web_api: true, allowed_channel_ids: [] } : { allowed_channel_ids: allowedSlackChannels }),
          },
        } : {}),
        ...(parsedGitHubRepositories.length > 0 ? { github_repositories: parsedGitHubRepositories } : {}),
        ...(skills.length > 0 ? { skills } : {}),
        ...(parsedPiPackages.length > 0 ? { pi_packages: parsedPiPackages } : {}),
        ...(wrapper ? { command_wrapper_template: wrapper } : {}),
        ...(systemPrompt ? { system_prompt: systemPrompt, system_prompt_mode: systemPromptMode } : {}),
        files: parsedProfileFiles,
        repositories: parsedProfileRepositories,
        session_state: sessionState,
        acp_capabilities: acpCapabilities,
        ...(policyYaml.trim() ? { policy_yaml: policyYaml.trim() } : {}),
      }

      let savedProfile: SessionProfile
      if (isEditing && editingProfile) {
        const updateData: UpdateSessionProfileRequest = {
          name: name.trim(),
          description: description.trim(),
          is_default: isDefault,
          selector_tags: selectorTags,
          selector_repositories: selectorRepositories,
          config: Object.keys(config).length > 0 ? config : undefined,
          ...(migrateCompatibleAPI.length > 0 ? {
            migrate_compatible_api: migrateCompatibleAPI,
            migration_base_version: editingProfile.version ?? 1,
            ...(Object.keys(namedMigrations).length > 0 ? { migration_secret_names: namedMigrations } : {}),
          } : {}),
        }
        savedProfile = await client.updateSessionProfile(editingProfile.id, updateData)
        const savedKeys = new Set(editableEnvironmentKeys(savedProfile?.config))
        if (removedKeys.some(key => savedKeys.has(key))) {
          setError('削除した環境変数が保存結果に残っています。ほかの変更は保存されている可能性があります。')
          return
        }
      } else {
        const scopeParams = createScope ?? getScopeParams()
        const createData: CreateSessionProfileRequest = {
          name: name.trim(),
          description: description.trim(),
          is_default: isDefault,
          ...(Object.keys(selectorTags).length > 0 ? { selector_tags: selectorTags } : {}),
          ...(selectorRepositories.length > 0 ? { selector_repositories: selectorRepositories } : {}),
          ...(Object.keys(config).length > 0 ? { config } : {}),
          ...scopeParams,
        }
        savedProfile = await client.createSessionProfile(createData)
      }

      setDirty(false)
      dirtyRef.current = false
      onSuccess(savedProfile)
    } catch (err) {
      console.error('Failed to save session profile:', err)
      setError(err instanceof Error ? err.message : 'セッションプロファイルの保存に失敗しました')
    } finally {
      setIsSubmitting(false)
    }
  }

  const active = profileSections.find(item => item.slug === section) ?? profileSections[0]
  useEffect(() => {
    if (active.slug !== 'runtime') return
    let cancelled = false
    async function loadRoles() {
      try {
        const roles = await createAgentAPIProxyClientFromStorage().getApiTokenRoles()
        if (!cancelled) {
          setAvailableAPIRoles(roles)
          setApiRoleLoadError(false)
        }
      } catch {
        if (!cancelled) setApiRoleLoadError(true)
      }
    }
    void loadRoles()
    return () => { cancelled = true }
  }, [active.slug])
  const permissionQuery = permissionSearch.trim().toLowerCase()
  const permissionLabels = new Map<string, string>(API_TOKEN_PERMISSIONS.map(id => [id, API_TOKEN_PERMISSION_LABELS[id]]))
  const selectedPermissions = apiTokenRoles.filter(id => id.includes(':'))
  const individualPermissions = [
    ...selectedPermissions,
    ...API_TOKEN_PERMISSIONS.filter(id => id !== 'admin' && !apiTokenRoles.includes(id)
      && (API_TOKEN_PERMISSION_LABELS[id].toLowerCase().includes(permissionQuery) || id.includes(permissionQuery))),
  ]
  const toggleGrant = (id: string, checked: boolean) => {
    setApiTokenRoles(current => checked ? [...current, id] : current.filter(value => value !== id))
    setDirty(true)
  }
  const apiRoleQuery = apiRoleSearch.trim().toLowerCase()
  const filteredAPIRoles = availableAPIRoles.filter(role => {
    if (role.permissions.includes('admin')) return false
    return role.id.includes(apiRoleQuery) || role.label.toLowerCase().includes(apiRoleQuery)
  })
  const apiRoleLabels = new Map(availableAPIRoles.map(role => [role.id, role.label]))
  const displayedAPIRoles = [
    ...apiTokenRoles.filter(id => !id.includes(':')).map(id => ({ id, label: apiRoleLabels.get(id) ?? id })),
    ...filteredAPIRoles.filter(role => !apiTokenRoles.includes(role.id)),
  ]
  const hrefFor = (slug: string) => {
    const query = new URLSearchParams(searchParams.toString())
    query.set('section', slug)
    return `${pathname}?${query}`
  }
  const groups = [...new Set(profileSections.map(item => item.group))].map(title => ({
    title, items: profileSections.filter(item => item.group === title).map(item => ({ ...item, href: hrefFor(item.slug) })),
  }))
  const leave = () => {
    if (!dirty || window.confirm('未保存の変更があります。破棄して移動しますか？')) onClose()
  }
  const nav = <SideNav groups={groups} activeHref={hrefFor(active.slug)} ariaLabel="セッションプロファイルの設定" header={<div className="px-3 py-2"><p className="text-xs text-gray-500">{isEditing ? 'セッションプロファイル' : '新しいプロファイル'} · {scope === 'team' ? teamId : '個人'}</p><p className="truncate font-semibold">{name || '名前未設定'}</p></div>} />
  const slackSecrets = availableSecrets.filter(secret =>
    secret.tags?.includes(SLACK_BOT_SECRET_TAG) && secret.keys?.includes('bot_token'))
  const savedSlackSecret = slackCredential.startsWith(SLACK_SECRET_PREFIX)
    && !slackSecrets.some(secret => SLACK_SECRET_PREFIX + secret.id === slackCredential)
  const savedSlackBot = slackCredential && slackCredential !== 'default'
    && !slackCredential.startsWith(SLACK_SECRET_PREFIX) && !slackBots.some(bot => bot.id === slackCredential)

  const renderCompatibleAPISecret = (agent: CompatibleAPIProvider) => {
    const id = compatibleAPISecretIds[agent] ?? ''
    const label = compatibleAPILabels[agent]
    const keepLegacy = canKeepLegacyConnection(agent)
    const migrateLegacy = canMigrateLegacyConnection(agent)
    const migrating = id === MIGRATE_COMPATIBLE_API_SECRET
    const savedConnection = !hasSecretReference(agent) ? legacyConfig?.[`${agent}_connection`] : undefined
    const defaultModel = {
      codex: codexDefaultModels.openai_compatible ?? '',
      claude: claudeDefaultModels.anthropic_compatible ?? '',
      pi: piDefaultModel,
    }[agent]
    const updateDefaultModel = (model: string) => {
      switch (agent) {
        case 'codex':
          setCodexDefaultModels(current => ({ ...current, openai_compatible: model }))
          break
        case 'claude':
          setClaudeDefaultModels(current => ({ ...current, anthropic_compatible: model }))
          break
        case 'pi':
          setPiDefaultModel(model)
          break
      }
      setDirty(true)
    }
    const fieldID = 'profile-' + agent + '-compatible-api-secret'
    const secrets = availableSecrets.filter(secret => {
      if (!secret.tags?.includes(COMPATIBLE_API_SECRET_TAG)) return false
      const keys = secret.keys ?? []
      const hasURL = keys.includes(agent + '_base_url')
      const hasKey = keys.includes(agent + '_api_key')
      if (hasURL || hasKey) return hasURL && hasKey

      const sharedURL = keys.includes('base_url')
      const sharedKey = keys.includes('api_key')
      if (sharedURL || sharedKey) return sharedURL && sharedKey

      const providerKeys = keys.filter(key => /^(codex|claude|pi)_(base_url|api_key)$/.test(key))
      return providerKeys.length === 2 && providerKeys.some(key =>
        key.endsWith('_base_url') && providerKeys.includes(key.replace(/_base_url$/, '_api_key')))
    })
    return <div className="space-y-3">
      <label htmlFor={fieldID} className="block text-sm font-medium">{label} の互換 API シークレット</label>
      <select id={fieldID} value={id} disabled={isSubmitting} required={!keepLegacy} onChange={e => {
        setCompatibleAPISecretIds(ids => ({ ...ids, [agent]: e.target.value }))
        setDirty(true)
      }} className="w-full px-3 py-2 text-sm border rounded-lg dark:bg-gray-700 dark:text-white">
        <option value="" disabled={!keepLegacy}>{keepLegacy ? '現在の接続を維持' : 'シークレットを選択'}</option>
        {migrateLegacy && <option value={MIGRATE_COMPATIBLE_API_SECRET}>保存済みの接続をシークレットに移行</option>}
        {secrets.map(secret => <option key={secret.id} value={secret.id}>{secret.name}</option>)}
        {id && id !== MIGRATE_COMPATIBLE_API_SECRET && !secrets.some(secret => secret.id === id) && <option value={id} disabled>保存済みのシークレット</option>}
      </select>
      <label className="block space-y-1 text-sm">
        <span>{label} のデフォルトモデル</span>
        <input value={defaultModel} onChange={event => updateDefaultModel(event.target.value)}
          placeholder="モデル ID を入力"
          className="w-full rounded-lg border px-3 py-2 dark:bg-gray-700 dark:text-white" />
      </label>
      {savedConnection?.base_url && (!id || migrating) && <div className="space-y-2 rounded-lg border p-3 text-sm">
        <p className="font-medium">{label} の現在の接続</p>
        <dl className="grid gap-x-3 gap-y-1 sm:grid-cols-[max-content_minmax(0,1fr)]">
          <dt className="text-gray-500">Base URL</dt>
          <dd className="break-all font-mono">{savedConnection.base_url}</dd>
          <dt className="text-gray-500">API パス</dt>
          <dd className="break-all font-mono">{savedConnection.endpoint_path || compatibleAPIDefaultPaths[agent]}{!savedConnection.endpoint_path && '（既定）'}</dd>
          <dt className="text-gray-500">API キー</dt>
          <dd>{savedConnection.has_api_key ? '••••••••（登録済み）' : '未登録'}</dd>
          {savedConnection.model && <>
            <dt className="text-gray-500">モデル</dt>
            <dd className="break-all font-mono">{savedConnection.model}</dd>
          </>}
        </dl>
      </div>}
      {migrating && <label className="block space-y-1 text-sm">
        <span>{label} の移行先シークレット名</span>
        <input value={migrationSecretNames[agent] ?? ''} placeholder={name.trim() + ' · ' + agent + ' 互換 API'}
          onChange={event => setMigrationSecretNames(names => ({ ...names, [agent]: event.target.value }))}
          className="w-full rounded-lg border px-3 py-2 dark:bg-gray-700 dark:text-white" />
      </label>}
    </div>
  }

  return (
    <main className="min-h-dvh bg-gray-50 dark:bg-gray-950 text-gray-900 dark:text-white">
      <div className="container mx-auto max-w-6xl px-4 py-6">
        <div className="mb-6 flex items-center gap-3">
          <button type="button" className="md:hidden p-2" aria-label="設定項目を開く" onClick={() => setDrawerOpen(true)}><PanelLeft className="h-5 w-5" /></button>
          <button type="button" onClick={leave} className="inline-flex items-center gap-2 text-sm text-gray-500 hover:text-gray-900 dark:hover:text-white"><ArrowLeft className="h-4 w-4" />プロファイル一覧に戻る</button>
        </div>
        <div className="flex gap-8">
          <aside className="hidden md:block">{nav}</aside>
          <form onSubmit={handleSubmit} onChange={() => setDirty(true)} className="min-w-0 flex-1">
            <SettingsPageHeader title={active.label} description="ベースの設定に、このプロファイルで指定した内容を上書きします。各項目の変更はまとめて保存されます。" />
            <p className="mb-5 text-sm text-gray-500">ベース: {settingsTeamId ? `チーム ${settingsTeamId}` : '既定の個人・チーム設定'}。未指定の認証方法・モデル・環境変数・MCP はベースの設定を使用します。</p>
            {error && <p role="alert" className="mb-4 rounded-md bg-red-50 p-3 text-sm text-red-700 dark:bg-red-900/20 dark:text-red-400">{error}</p>}
            <fieldset disabled={isSubmitting} className="space-y-5">
            {active.slug === 'history' && <div className="space-y-4">
              {!editingProfile ? (
                <Alert>バージョン履歴はプロファイルを最初に保存した後で利用できます。</Alert>
              ) : versionsLoading ? (
                <p role="status" className="text-sm text-gray-500">履歴を読み込んでいます...</p>
              ) : versions.length === 0 ? (
                <Alert tone="warning">バージョン履歴を読み込めませんでした。</Alert>
              ) : (
                <>
                  <Alert>最新版に加えて直前3版を保持します。ロールバックすると、選んだ内容を持つ新しい版が作成されます。</Alert>
                  <div className="space-y-3">
                    {versions.map((profile, index) => (
                      <div key={profile.version} className="rounded-lg border border-gray-200 bg-white p-4 dark:border-gray-700 dark:bg-gray-900">
                        <div className="flex flex-wrap items-center justify-between gap-3">
                          <div>
                            <div className="flex items-center gap-2">
                              <span className="font-semibold">v{profile.version}</span>
                              {index === 0 && <StatusPill tone="success">最新版</StatusPill>}
                            </div>
                            <p className="mt-1 text-xs text-gray-500">{new Date(profile.updated_at).toLocaleString()} · {profile.name}</p>
                          </div>
                          {index > 0 && (
                            <button type="button" className={actionClass('secondary')} disabled={rollbackVersion !== null} onClick={() => void handleRollback(profile.version)}>
                              {rollbackVersion === profile.version ? '復元中...' : 'この版へロールバック'}
                            </button>
                          )}
                        </div>
                      </div>
                    ))}
                  </div>
                </>
              )}
            </div>}
            {active.slug === 'basic' && <div className="space-y-5">
{/* Name */}
            <div>
              <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                名前 <span className="text-red-500">*</span>
              </label>
              <input
                type="text"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="例: my-profile"
                className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm bg-white dark:bg-gray-700 text-gray-900 dark:text-white focus:outline-none focus:ring-2 focus:ring-blue-500 dark:focus:ring-blue-400"
                required
              />
            </div>

            {/* Description */}
            <div>
              <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                説明
              </label>
              <textarea
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                placeholder="このプロファイルの用途を説明してください"
                rows={2}
                className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm bg-white dark:bg-gray-700 text-gray-900 dark:text-white focus:outline-none focus:ring-2 focus:ring-blue-500 resize-y"
              />
            </div>

{/* is_default */}
            <div>
              <label className="flex items-start gap-2 cursor-pointer">
                <input
                  type="checkbox"
                  checked={isDefault}
                  onChange={(e) => setIsDefault(e.target.checked)}
                  className="mt-0.5 h-4 w-4 rounded border-gray-300 dark:border-gray-600 text-blue-600 focus:ring-blue-500 cursor-pointer"
                />
                <div>
                  <span className="text-sm font-medium text-gray-700 dark:text-gray-300">
                    デフォルトプロファイルに設定する
                  </span>
                  <p className="text-xs text-gray-500 dark:text-gray-400 mt-0.5">
                    セッション作成時にこのプロファイルをデフォルトとして使用します。
                  </p>
                </div>
              </label>
            </div>

            <div>
              <label htmlFor="session-profile-repository-selector" className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                リポジトリ自動選択
              </label>
              <textarea
                id="session-profile-repository-selector"
                value={repositorySelector}
                onChange={(e) => setRepositorySelector(e.target.value)}
                rows={3}
                placeholder={'例: org/repo\norg/another-repo'}
                className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm bg-white dark:bg-gray-700 text-gray-900 dark:text-white focus:outline-none focus:ring-2 focus:ring-blue-500 dark:focus:ring-blue-400"
              />
              <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">
                1行に1つ owner/repository を入力すると、いずれかのリポジトリのセッション起動時にこのプロファイルを自動選択します。
              </p>
            </div>

            
            </div>}
            {active.slug === 'storages' && <ProfileStorageSettings
              key={`${storageScope.scope}:${storageScope.team_id ?? ''}`}
              scope={storageScope.scope}
              teamId={storageScope.team_id}
              agentType={agentType}
              sessionState={sessionState}
              onSessionStateChange={value => { setSessionState(value); setDirty(true) }}
              attachments={storages}
              onAttachmentsChange={value => { setStorages(value); setDirty(true) }}
            />}
            {active.slug === 'inheritance' && <div className="space-y-5">
            <div>
              <label htmlFor="profile-settings-team" className="block text-sm font-medium mb-1">ベースにする設定</label>
              <select id="profile-settings-team" value={settingsTeamId} onChange={e => { setSettingsTeamId(e.target.value); if (slackCredential.startsWith(SLACK_SECRET_PREFIX)) { setSlackCredential(''); setSlackWebAPI(false) }; setCompatibleAPISecretIds({}); setCreatedSecretName(''); setDirty(true) }} className="w-full px-3 py-2 text-sm border rounded-lg dark:bg-gray-700 dark:text-white">
                <option value="">既定の個人・チーム設定</option>
                {[...new Set([...availableTeams, ...(settingsTeamId ? [settingsTeamId] : [])])].filter(team => {
                  const scope = editingProfile ?? createScope ?? getScopeParams()
                  return scope.scope !== 'team' || scope.team_id === team
                }).map(team => <option key={team} value={team}>チーム: {team}</option>)}
              </select>
              <p className="text-xs text-gray-500 mt-2">選んだチームの設定をベースにします。認証方法・モデル・環境変数・MCP は、このプロファイルで指定した項目だけ上書きします。チームの設定自体は変更されません。</p>
            </div>

            <div>
              <label htmlFor="profile-source" className="block text-sm font-medium mb-1">設定ソースプロファイル</label>
              <select
                id="profile-source"
                value={sourceProfileId}
                onChange={(e) => { setSourceProfileId(e.target.value); setDirty(true) }}
                className="w-full px-3 py-2 text-sm border rounded-lg dark:bg-gray-700 dark:text-white"
              >
                <option value="">プロファイルを参照しない</option>
                {availableProfiles
                  .filter(profile => profile.id !== editingProfile?.id)
                  .map(profile => (
                    <option key={profile.id} value={profile.id}>{profile.scope === 'team' ? `チーム: ${profile.team_id} / ` : ''}{profile.name}</option>
                  ))}
              </select>
              <p className="text-xs text-gray-500 mt-2">参照先プロファイルの設定と選択済み Secret を取り込みます。個人プロファイルでは、所属チームのプロファイルも親にできます。このプロファイルの同名設定が優先されます。</p>
            </div>

            </div>}
            {active.slug === 'authentication' && <div className="space-y-5">
            <div className="space-y-2 rounded-lg border p-4">
              <button type="button" onClick={() => { setSecretKind('compatible'); secretDialog.current?.showModal() }}
                className="rounded-md border px-3 py-2 text-sm font-medium hover:bg-gray-50 dark:hover:bg-gray-800">
                互換 API シークレットを新規作成
              </button>
              <p className="text-xs text-gray-500">作成したシークレットは、下のエージェント別の一覧から選択できます。</p>
              {createdSecretName && <p role="status" className="text-sm">「{createdSecretName}」を作成しました。</p>}
            </div>
            <div>
              <label htmlFor="profile-codex-auth" className="block text-sm font-medium mb-1">Codex の認証方法</label>
              <select id="profile-codex-auth" disabled={isSubmitting} value={codexAuthMode} onChange={e => { setCodexAuthMode(e.target.value as typeof codexAuthMode); setDirty(true) }} className="w-full px-3 py-2 text-sm border rounded-lg dark:bg-gray-700 dark:text-white">
                <option value="">ベースの認証方法を使う</option>
                <option value="auth_json">ChatGPT / auth.json</option>
                <option value="openai_compatible">OpenAI 互換 API</option>
              </select>
            </div>
            {codexAuthMode === 'openai_compatible' && renderCompatibleAPISecret('codex')}
            <div>
              <label htmlFor="profile-claude-auth" className="block text-sm font-medium mb-1">Claude Code の認証方法</label>
              <select id="profile-claude-auth" disabled={isSubmitting} value={claudeAuthMode} onChange={e => { setClaudeAuthMode(e.target.value as typeof claudeAuthMode); setDirty(true) }} className="w-full px-3 py-2 text-sm border rounded-lg dark:bg-gray-700 dark:text-white">
                <option value="">ベースの認証方法を使う</option>
                <option value="oauth">Claude OAuth</option>
                <option value="bedrock">AWS Bedrock</option>
                <option value="anthropic_compatible">Anthropic 互換 API</option>
              </select>
              <p className="text-xs text-gray-500 mt-2">認証方法を選ぶと、このプロファイルで使う方法を上書きします。</p>
            </div>

            {claudeAuthMode === 'anthropic_compatible' && renderCompatibleAPISecret('claude')}

            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" disabled={isSubmitting} checked={piCompatibleAPI} onChange={e => { setPiCompatibleAPI(e.target.checked); setDirty(true) }} />
              Pi で互換 API を使う
            </label>
            {piCompatibleAPI && renderCompatibleAPISecret('pi')}

            <div>
              <label htmlFor="profile-github-repositories" className="block text-sm font-medium mb-1">クローン可能な追加リポジトリ</label>
              <textarea id="profile-github-repositories" value={githubRepositories}
                onChange={event => { setGitHubRepositories(event.target.value); setDirty(true) }}
                rows={5} placeholder={'^owner/repository$\n^owner/service-[a-z]+$'}
                className="w-full rounded-md border bg-white p-2 font-mono text-xs dark:bg-gray-800" />
              <p className="mt-2 text-xs text-gray-500">1行に1つ、RE2正規表現を指定します。リポジトリ名全体に適用され、チーム設定のリストに追加されます。</p>
            </div>

            <fieldset className="space-y-3">
              <legend className="text-sm font-medium">Slack 投稿</legend>
              <div>
                <label htmlFor="profile-slack-bot" className="block text-sm mb-1">Slackbot</label>
                <select id="profile-slack-bot" value={slackCredential} disabled={isSubmitting}
                  onChange={event => { setSlackCredential(event.target.value); setSlackWebAPI(false); setDirty(true) }}
                  className="w-full rounded-md border bg-white p-2 text-sm dark:bg-gray-800">
                  <option value="">Slack 投稿を設定しない</option>
                  <option value="default">サーバーのデフォルト Slackbot</option>
                  {slackBots.map(bot => <option key={bot.id} value={bot.id}>{bot.name}</option>)}
                  {slackSecrets.map(secret => <option key={secret.id} value={SLACK_SECRET_PREFIX + secret.id}>{secret.name}（シークレット）</option>)}
                  {savedSlackSecret && <option value={slackCredential} disabled>保存済みのシークレット</option>}
                  {savedSlackBot && <option value={slackCredential} disabled>保存済みの Slackbot（{slackCredential}）</option>}
                </select>
              </div>
              {slackCredential === 'default' && <p className="text-sm text-gray-500">サーバーで既定の Bot トークンとプロファイルからの投稿許可が設定されている場合に使えます。</p>}
              <button type="button" disabled={isSubmitting}
                onClick={() => { setSecretKind('slack'); secretDialog.current?.showModal() }}
                className="text-sm font-medium text-blue-600 dark:text-blue-400">
                Slackbot トークンのシークレットを新規作成
              </button>
              {slackCredential.startsWith(SLACK_SECRET_PREFIX) && <label className="flex items-start gap-2 text-sm">
                <input type="checkbox" checked={slackWebAPI} disabled={isSubmitting}
                  onChange={event => { setSlackWebAPI(event.target.checked); setDirty(true) }} />
                Slack Web API 全体を許可する（Bot トークンのスコープに従い、チャンネル制限なし）
              </label>}
              {slackCredential && !slackWebAPI && <div>
                <label htmlFor="profile-slack-channels" className="block text-sm mb-1">投稿を許可するチャンネル ID（1 行に 1 つ、空欄なら全チャンネル）</label>
                <textarea id="profile-slack-channels" value={slackChannels} disabled={isSubmitting} rows={3}
                  onChange={event => { setSlackChannels(event.target.value); setDirty(true) }}
                  className="w-full rounded-md border bg-white p-2 font-mono text-xs dark:bg-gray-800" />
              </div>}
            </fieldset>

            </div>}
            {active.slug === 'agent' && <div className="space-y-5">
{/* Agent Type */}
                  <div>
                    <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-2">
                      エージェントタイプ
                    </label>
                    <div className="space-y-2">
                      {([
                        { value: '', label: 'デフォルト', description: '継承元のエージェント設定を使用します' },
                        { value: 'auto', label: '自動選択', description: 'Codex の互換 API または auth.json があれば Codex ACP、それ以外は Claude ACP' },
                        { value: 'claude-legacy', label: 'Claude Legacy', description: 'Claude の従来の実行方式' },
                        { value: 'claude-acp', label: 'Claude ACP', description: 'Claude Code を使用します' },
                        { value: 'codex-acp', label: 'Codex ACP', description: 'Codex を使用します' },
                        { value: 'pi', label: 'Pi', description: '登録した互換 API に接続する Pi を使用します' },
                        { value: 'cursor', label: 'Cursor ACP', description: 'Cursor を使用します' },
                        { value: 'antigravity', label: 'Antigravity', description: 'Google Antigravity を使用します' },
                      ]).map(({ value: v, label, description }) => (
                        <label key={v} className="flex items-start cursor-pointer group">
                          <input
                            type="radio"
                            name="profile-agent-type"
                            value={v}
                            checked={agentType === v}
                            onChange={() => setAgentType(v)}
                            className="mt-0.5 w-3.5 h-3.5 text-blue-600 border-gray-300 dark:border-gray-600 focus:ring-blue-500"
                          />
                          <span className="ml-2">
                            <span className="block text-xs font-medium text-gray-600 dark:text-gray-400 group-hover:text-gray-800 dark:group-hover:text-gray-200">
                              {label}
                            </span>
                            <span className="block text-xs text-gray-400 dark:text-gray-500 mt-0.5">
                              {description}
                            </span>
                          </span>
                        </label>
                      ))}
                    </div>
                  </div>

                  
              <div className="space-y-4 border-t border-gray-200 pt-5 dark:border-gray-700">
                <div>
                  <h3 className="text-sm font-medium">ACP capability</h3>
                  <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">
                    既定では、インタラクティブ起動でエージェントが対応する質問機能のみを有効にし、自律起動ではすべてオフにします。スケジュール、Webhook、SlackBot、単発起動には自律起動の設定が適用されます。
                  </p>
                </div>
                {acpLaunchModes.map(([mode, label]) => {
                  const selection = acpCapabilities[mode]
                  return (
                    <fieldset key={mode} className="space-y-2">
                      <legend className="text-sm font-medium">{label}</legend>
                      <label className="flex items-center gap-2 py-1 text-sm">
                        <input
                          type="checkbox"
                          checked={selection === undefined}
                          onChange={e => {
                            setACPCapabilities({ ...acpCapabilities, [mode]: e.target.checked ? undefined : acpCapabilityDefaults[mode] })
                            setDirty(true)
                          }}
                        />
                        継承した設定・起動モードの既定値を使う
                      </label>
                      {selection !== undefined && (
                        <div className="grid gap-x-4 sm:grid-cols-2">
                          {acpCapabilityOptions.map(([id, capability]) => (
                            <label key={id} className="flex min-h-8 items-center gap-2 text-sm">
                              <input
                                type="checkbox"
                                checked={selection.includes(id)}
                                onChange={e => {
                                  const updated = e.target.checked ? [...selection, id] : selection.filter(value => value !== id)
                                  setACPCapabilities({ ...acpCapabilities, [mode]: updated })
                                  setDirty(true)
                                }}
                              />
                              {capability}
                            </label>
                          ))}
                        </div>
                      )}
                    </fieldset>
                  )
                })}
              </div>
            </div>}
            {active.slug === 'models' && <div className="space-y-5">
                  <div className="space-y-3">
                    <p className="text-sm font-medium">エージェントごとのモデル</p>
                    <p className="text-xs text-gray-500">認証方式別の値が最優先です。「全認証方式」は個別の値がない場合のフォールバックとして使われます。</p>
                    <label className="block text-sm">認証方式
                      <select aria-label="デフォルトモデルの認証方式" value={defaultModelTarget}
                        onChange={e => setDefaultModelTarget(e.target.value as DefaultModelTarget)}
                        className="w-full rounded-md border bg-white p-2 dark:bg-gray-800">
                        {DEFAULT_MODEL_TARGETS.map(({ value, label }) => {
                          const [agent, mode] = value.split(':')
                          const configured = mode === 'all'
                            ? Boolean((agent === 'codex' ? codexModel : claudeModel).trim())
                            : agent === 'codex'
                            ? Boolean(codexDefaultModels[mode as keyof typeof codexDefaultModels]?.trim())
                            : Boolean(claudeDefaultModels[mode as keyof typeof claudeDefaultModels]?.trim())
                          return <option key={value} value={value}>{label}{configured ? ' （設定済み）' : ''}</option>
                        })}
                      </select>
                    </label>
                    <label className="block text-sm">デフォルトモデル
                      <input aria-label="認証方式別のデフォルトモデル"
                        value={defaultModelTarget.startsWith('codex:')
                          ? defaultModelTarget === 'codex:all' ? codexModel : codexDefaultModels[defaultModelTarget.slice(6) as keyof typeof codexDefaultModels] ?? ''
                          : defaultModelTarget === 'claude:all' ? claudeModel : claudeDefaultModels[defaultModelTarget.slice(7) as keyof typeof claudeDefaultModels] ?? ''}
                        onChange={e => {
                          if (defaultModelTarget === 'codex:all') {
                            setCodexModel(e.target.value)
                          } else if (defaultModelTarget === 'claude:all') {
                            setClaudeModel(e.target.value)
                          } else if (defaultModelTarget.startsWith('codex:')) {
                            setCodexDefaultModels(current => ({ ...current, [defaultModelTarget.slice(6)]: e.target.value }))
                          } else {
                            setClaudeDefaultModels(current => ({ ...current, [defaultModelTarget.slice(7)]: e.target.value }))
                          }
                          setDirty(true)
                        }}
                        placeholder="接続設定から継承" className="w-full rounded-md border bg-white p-2 dark:bg-gray-800" />
                    </label>
                    <label className="block text-sm">モデル候補（ACP チャットの切り替え候補）
                      <textarea aria-label="モデル候補" value={modelOptions}
                        onChange={e => { setModelOptions(e.target.value); setDirty(true) }}
                        placeholder={'1 行に 1 つ入力\nsonnet\nopus'}
                        rows={3}
                        className="w-full rounded-md border bg-white p-2 font-mono text-xs dark:bg-gray-800" />
                    </label>
                    <p className="text-xs text-gray-500">セッション情報パネルの「Switch Model」に表示する候補です（エージェントが提示する候補も常に表示されます）。codex-acp ではここで指定した候補が Codex のモデルカタログに登録され、セッション開始後に選択できます。登録に失敗した場合や Claude では、エージェントが候補を拒否することがあるため、切り替えに失敗するときは既定モデル（Codex / Claude モデル ID）を変えて新しいセッションを開始してください。</p>
                  </div>

                  
            </div>}
            {active.slug === 'mcp' && <div className="space-y-5">
{/* MCP Servers */}
                  <div>
                    <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                      MCP サーバー
                    </label>
                    <p className="text-xs text-gray-500 dark:text-gray-400 mb-3">
                      個人・チーム設定の MCP サーバーを継承します。同じ名前のサーバーは、このプロファイルの設定で上書きされます。
                    </p>
                    <MCPServerSettings servers={mcpServers} onChange={value => { setMcpServers(value); setDirty(true) }} />
                  </div>

                  
            </div>}
            {active.slug === 'skills' && <div className="space-y-5">
              <div>
                <p className="mb-3 text-xs text-gray-500 dark:text-gray-400">
                  個人・チーム設定の Skills に、このプロファイルの package source を追加します。実際の導入先はセッションの agent type から Claude Code または Codex の一方だけが選ばれます。
                </p>
                <SkillSettings skills={skills} onChange={value => { setSkills(value); setDirty(true) }} />
                <div className="mt-6">
                  <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">Pi packages</label>
                  <p className="text-xs text-gray-500 dark:text-gray-400 mb-2">Pi 起動前に導入する package source を1行ずつ指定します。Git管理のハーネスは <code>git:github.com/org/pi-harness@v1</code> のように指定できます。</p>
                  <textarea value={piPackages} onChange={event => { setPiPackages(event.target.value); setDirty(true) }} rows={4} placeholder={'git:github.com/org/pi-harness@v1'} className="w-full rounded-md border border-gray-300 bg-white px-3 py-2 font-mono text-sm text-gray-900 dark:border-gray-600 dark:bg-gray-800 dark:text-white" />
                </div>
              </div>
            </div>}
            {active.slug === 'environment' && <div className="space-y-5">
{/* Environment Variables */}
                  <div>
                    <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-2">
                      環境変数
                    </label>
                    <div className="space-y-2">
                      {envPairs.map((pair, idx) => (
                        <div key={idx} className="rounded border border-gray-200 dark:border-gray-600 p-2 space-y-1.5 bg-gray-50 dark:bg-gray-900/40">
                          <input
                            type="text"
                            value={pair.key}
                            onChange={(e) => updatePair(envPairs, setEnvPairs, idx, 'key', e.target.value)}
                            placeholder="KEY"
                            className="w-full px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded text-xs bg-white dark:bg-gray-700 text-gray-900 dark:text-white font-mono focus:outline-none focus:ring-1 focus:ring-blue-500"
                          />
                          <div className="flex items-center gap-2">
                            <input
                              type="text"
                              value={pair.value}
                              onChange={(e) => updatePair(envPairs, setEnvPairs, idx, 'value', e.target.value)}
                              placeholder={editingProfile?.config?.environment_keys?.includes(pair.key) ? '保存済み（空欄なら保持）' : 'value'}
                              className="flex-1 min-w-0 px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded text-xs bg-white dark:bg-gray-700 text-gray-900 dark:text-white font-mono focus:outline-none focus:ring-1 focus:ring-blue-500"
                            />
                            <button
                              type="button"
                              aria-label={`環境変数 ${pair.key} を削除`}
                              onClick={() => {
                                setBindings(current => current.filter(b => b.kind !== 'env' || b.name !== pair.key.trim()))
                                removePair(envPairs, setEnvPairs, idx)
                              }}
                              className="shrink-0 p-1 text-gray-400 hover:text-red-500 dark:hover:text-red-400"
                            >
                              <svg className="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
                              </svg>
                            </button>
                          </div>
                        </div>
                      ))}
                      <button
                        type="button"
                        onClick={() => addPair(setEnvPairs)}
                        className="text-xs text-blue-600 dark:text-blue-400 hover:text-blue-800 dark:hover:text-blue-300 flex items-center gap-1"
                      >
                        <svg className="w-3 h-3" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                          <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 6v6m0 0v6m0-6h6m-6 0H6" />
                        </svg>
                        追加
                      </button>
                    </div>
                  </div>

                  
            </div>}
            {active.slug === 'system-prompt' && <div className="space-y-5">
              <div>
                <label htmlFor="session-profile-system-prompt" className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                  エージェントへの指示
                </label>
                <p className="text-xs text-gray-500 dark:text-gray-400 mb-2">
                  セッション起動時に、選択されたエージェントが読み込む指示ファイルとして配置します。Claude では CLAUDE.md、それ以外の対応エージェントでは AGENTS.md が使用されます。
                </p>
                <textarea
                  id="session-profile-system-prompt"
                  value={systemPrompt}
                  onChange={event => setSystemPrompt(event.target.value)}
                  rows={18}
                  placeholder={'# Instructions\n\nこのセッションでエージェントが従う指示を入力してください。'}
                  className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm bg-white dark:bg-gray-700 text-gray-900 dark:text-white font-mono resize-y focus:outline-none focus:ring-2 focus:ring-blue-500"
                />
                <label htmlFor="session-profile-system-prompt-mode" className="mt-4 block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                  ベースプロファイルの指示
                </label>
                <select
                  id="session-profile-system-prompt-mode"
                  value={systemPromptMode}
                  onChange={event => setSystemPromptMode(event.target.value as 'override' | 'append')}
                  disabled={!sourceProfileId}
                  className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm bg-white dark:bg-gray-700 text-gray-900 dark:text-white disabled:opacity-60 focus:outline-none focus:ring-2 focus:ring-blue-500"
                >
                  <option value="override">上書きする</option>
                  <option value="append">後ろに追記する</option>
                </select>
                <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">
                  {sourceProfileId ? '追記では、ベースプロファイルの指示の後ろにこの内容を追加します。' : '空欄の場合は、エージェントイメージに含まれる既定の指示を使用します。'}
                </p>
              </div>
            </div>}
            {active.slug === 'secrets' && <div className="space-y-5">
              <SecretBindingEditor key={settingsTeamId || teamId || 'personal'} profile files={profileFiles.map(file => file.path.trim()).filter(Boolean)} scope={settingsTeamId || (scope === 'team' ? teamId : undefined)} secrets={availableSecrets} servers={Object.keys(mcpServers)} saved={legacyConfig?.secret_bindings} bindings={bindings} onChange={next => { setBindings(next); setDirty(true) }} />
              <div>
                <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">設定から引き継ぐシークレット</label>
                <p className="text-xs text-gray-500 dark:text-gray-400 mb-3">
                  シークレット名にチェックを入れると今後追加されるキーも含めてすべて使用します。必要なキーだけを個別に選ぶこともできます。
                </p>
                {availableSecrets.length === 0 ? (
                  <div className="rounded-lg bg-gray-50 py-8 text-center text-sm text-gray-500 dark:bg-gray-800 dark:text-gray-400">
                    利用できるシークレットがありません。設定の「シークレット」から追加してください。
                  </div>
                ) : (
                  <ProfileSecretSelector secrets={availableSecrets} ids={selectedSecretIds} selections={secretKeys}
                    onChange={(ids, keys) => {
                      setSelectedSecretIds(ids)
                      setSecretKeys(keys)
                      setDirty(true)
                    }} />
                )}
                {selectedSecretIds.length === 0 && availableSecrets.length > 0 && <p className="mt-3 text-xs text-gray-500">このプロファイルで追加するシークレットはありません。</p>}
              </div>
            </div>}
            {active.slug === 'files' && <div className="space-y-5">
                  <div>
                    <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">事前配置リポジトリ</label>
                    <p className="text-xs text-gray-500 dark:text-gray-400 mb-2">エージェントの起動前に clone するリポジトリと配置先を指定します。メインの作業リポジトリは変更しません。</p>
                    {profileRepositories.length === 0 && <p className="text-xs text-gray-400 dark:text-gray-500">登録済みリポジトリはありません。</p>}
                    <div className="space-y-3">
                      {profileRepositories.map((repository, idx) => (
                        <div key={idx} className="rounded border border-gray-200 dark:border-gray-600 p-3 space-y-2 bg-gray-50 dark:bg-gray-900/40">
                          <div className="flex items-end gap-2">
                            <div className="min-w-0 flex-1">
                              <label htmlFor={`profile-repository-${idx}-name`} className="block text-xs text-gray-500 dark:text-gray-400 mb-1">リポジトリ</label>
                              <input id={`profile-repository-${idx}-name`} value={repository.repository} onChange={e => updateProfileRepository(idx, 'repository', e.target.value)} placeholder="owner/repository" className="w-full px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded text-xs bg-white dark:bg-gray-700 font-mono" />
                            </div>
                            <button type="button" aria-label={`リポジトリ ${idx + 1} を削除`} onClick={() => removeProfileRepository(idx)} className="p-1 text-gray-400 hover:text-red-500">×</button>
                          </div>
                          <div>
                            <label htmlFor={`profile-repository-${idx}-path`} className="block text-xs text-gray-500 dark:text-gray-400 mb-1">配置先</label>
                            <input id={`profile-repository-${idx}-path`} value={repository.path} onChange={e => updateProfileRepository(idx, 'path', e.target.value)} placeholder="/home/agentapi/workdir/shared" className="w-full px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded text-xs bg-white dark:bg-gray-700 font-mono" />
                          </div>
                          <div>
                            <label htmlFor={`profile-repository-${idx}-branch`} className="block text-xs text-gray-500 dark:text-gray-400 mb-1">ブランチ（任意）</label>
                            <input id={`profile-repository-${idx}-branch`} value={repository.branch || ''} onChange={e => updateProfileRepository(idx, 'branch', e.target.value)} placeholder="main" className="w-full px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded text-xs bg-white dark:bg-gray-700 font-mono" />
                          </div>
                        </div>
                      ))}
                    </div>
                    <button type="button" onClick={addProfileRepository} className="mt-2 text-xs text-blue-600 dark:text-blue-400 hover:text-blue-800">リポジトリを追加</button>
                  </div>
                  <div>
                    <label htmlFor="profile-repository-connection" className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">トークンコネクション</label>
                    <select id="profile-repository-connection" value={connectionId} onChange={event => { setConnectionId(event.target.value); setDirty(true) }} className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm bg-white dark:bg-gray-700">
                      <option value="">リポジトリ owner から自動選択</option>
                      {linkedConnections.map(identity => <option key={identity.id} value={identity.connection_id}>{identity.connection_name} ({identity.login})</option>)}
                    </select>
                    <p className="mt-1 text-xs text-gray-500">この connection の token をメインリポジトリと事前配置リポジトリの clone に使用します。</p>
                  </div>
                  <div>
                    <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                      登録ファイル
                    </label>
                    <p className="text-xs text-gray-500 dark:text-gray-400 mb-2">
                      このプロファイルでセッション起動時に配置するファイルを登録します。パスは絶対パスで指定してください。
                    </p>
                    {profileFiles.length === 0 && (
                      <p className="text-xs text-gray-400 dark:text-gray-500">登録済みファイルはありません。</p>
                    )}
                    <div className="space-y-3">
                      {profileFiles.map((file, idx) => (
                        <div key={idx} className="rounded border border-gray-200 dark:border-gray-600 p-3 space-y-2 bg-gray-50 dark:bg-gray-900/40">
                          <div className="flex items-end gap-2">
                            <div className="min-w-0 flex-1">
                              <label htmlFor={`profile-file-${idx}-name`} className="block text-xs text-gray-500 dark:text-gray-400 mb-1">表示名</label>
                              <input
                                type="text"
                                id={`profile-file-${idx}-name`}
                                value={file.name || ''}
                                onChange={e => updateProfileFile(idx, 'name', e.target.value)}
                                placeholder="SSH 鍵"
                                className="w-full px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded text-xs bg-white dark:bg-gray-700 text-gray-900 dark:text-white focus:outline-none focus:ring-1 focus:ring-blue-500"
                              />
                            </div>
                            <button
                              type="button"
                              aria-label={`ファイル ${idx + 1} を削除`}
                              onClick={() => removeProfileFile(idx)}
                              className="p-1 text-gray-400 hover:text-red-500 dark:hover:text-red-400"
                            >
                              <svg className="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
                              </svg>
                            </button>
                          </div>
                          <div>
                            <label htmlFor={`profile-file-${idx}-path`} className="block text-xs text-gray-500 dark:text-gray-400 mb-1">配置パス</label>
                            <input
                              type="text"
                              id={`profile-file-${idx}-path`}
                              value={file.path}
                              onChange={e => updateProfileFile(idx, 'path', e.target.value)}
                              placeholder="/home/agentapi/.ssh/id_rsa"
                              className="w-full px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded text-xs bg-white dark:bg-gray-700 text-gray-900 dark:text-white font-mono focus:outline-none focus:ring-1 focus:ring-blue-500"
                            />
                          </div>
                          <div>
                            <label htmlFor={`profile-file-${idx}-content`} className="block text-xs text-gray-500 dark:text-gray-400 mb-1">内容</label>
                            <textarea
                              id={`profile-file-${idx}-content`}
                              value={file.content || ''}
                              onChange={e => updateProfileFile(idx, 'content', e.target.value)}
                              rows={4}
                              placeholder={file.has_content ? '保存済み（空欄なら保持）' : undefined}
                              className="w-full px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded text-xs bg-white dark:bg-gray-700 text-gray-900 dark:text-white font-mono resize-y focus:outline-none focus:ring-1 focus:ring-blue-500"
                            />
                            {file.has_content && !file.content && <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">内容は再表示されません。変更する場合だけ入力してください。</p>}
                          </div>
                          <div>
                            <label htmlFor={`profile-file-${idx}-permissions`} className="block text-xs text-gray-500 dark:text-gray-400 mb-1">パーミッション</label>
                            <input
                              type="text"
                              id={`profile-file-${idx}-permissions`}
                              value={file.permissions || ''}
                              onChange={e => updateProfileFile(idx, 'permissions', e.target.value)}
                              placeholder="0600"
                              className="w-24 px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded text-xs bg-white dark:bg-gray-700 text-gray-900 dark:text-white font-mono focus:outline-none focus:ring-1 focus:ring-blue-500"
                            />
                          </div>
                        </div>
                      ))}
                    </div>
                    <button
                      type="button"
                      onClick={addProfileFile}
                      className="mt-2 text-xs text-blue-600 dark:text-blue-400 hover:text-blue-800 dark:hover:text-blue-300"
                    >
                      ファイルを追加
                    </button>
                  </div>
{/* 同期しないファイルパス */}
                  <div>
                    <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                      同期しないファイルパス
                    </label>
                    <p className="text-xs text-gray-500 dark:text-gray-400 mb-2">
                      変更を保存先へ同期しない管理ファイルのパスを 1 行に 1 つ指定します。
                    </p>
                    <textarea
                      value={unsyncedFilePaths}
                      onChange={e => setUnsyncedFilePaths(e.target.value)}
                      placeholder="/home/agentapi/.codex/auth.json"
                      rows={3}
                      className="w-full px-3 py-2 text-xs border border-gray-300 dark:border-gray-600 rounded-lg focus:outline-none focus:ring-2 focus:ring-blue-500 dark:bg-gray-700 dark:text-white font-mono resize-y"
                    />
                  </div>

            </div>}
            {active.slug === 'tags' && <div className="space-y-5">
{/* Tags */}
                  <div>
                    <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-2">
                      タグ
                    </label>
                    <div className="space-y-2">
                      {tagPairs.map((pair, idx) => (
                        <div key={idx} className="rounded border border-gray-200 dark:border-gray-600 p-2 space-y-1.5 bg-gray-50 dark:bg-gray-900/40">
                          <input
                            type="text"
                            value={pair.key}
                            onChange={(e) => updatePair(tagPairs, setTagPairs, idx, 'key', e.target.value)}
                            placeholder="key"
                            className="w-full px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded text-xs bg-white dark:bg-gray-700 text-gray-900 dark:text-white font-mono focus:outline-none focus:ring-1 focus:ring-blue-500"
                          />
                          <div className="flex items-center gap-2">
                            <input
                              type="text"
                              value={pair.value}
                              onChange={(e) => updatePair(tagPairs, setTagPairs, idx, 'value', e.target.value)}
                              placeholder="value"
                              className="flex-1 min-w-0 px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded text-xs bg-white dark:bg-gray-700 text-gray-900 dark:text-white font-mono focus:outline-none focus:ring-1 focus:ring-blue-500"
                            />
                            <button
                              type="button"
                              onClick={() => removePair(tagPairs, setTagPairs, idx)}
                              className="shrink-0 p-1 text-gray-400 hover:text-red-500 dark:hover:text-red-400"
                            >
                              <svg className="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
                              </svg>
                            </button>
                          </div>
                        </div>
                      ))}
                      <button
                        type="button"
                        onClick={() => addPair(setTagPairs)}
                        className="text-xs text-blue-600 dark:text-blue-400 hover:text-blue-800 dark:hover:text-blue-300 flex items-center gap-1"
                      >
                        <svg className="w-3 h-3" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                          <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 6v6m0 0v6m0-6h6m-6 0H6" />
                        </svg>
                        追加
                      </button>
                    </div>
                  </div>


            </div>}
            {active.slug === 'pool' && <div className="space-y-5">
{/* Session Runner Pool */}
                  <div>
                    <label htmlFor="session-profile-pool" className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                      Session Runner Pool
                    </label>
                    <p className="text-xs text-gray-500 dark:text-gray-400 mb-2">
                      このプロファイルで作成するセッションの実行先Poolを指定します。空欄の場合は自動選択されます。
                    </p>
                    <select
                      id="session-profile-pool"
                      value={pool}
                      onChange={(e) => setPool(e.target.value)}
                      className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm bg-white dark:bg-gray-700 text-gray-900 dark:text-white focus:outline-none focus:ring-2 focus:ring-blue-500 dark:focus:ring-blue-400"
                    >
                      <option value="">自動選択</option>
                      {pool && !availablePools.some((availablePool) => availablePool.name === pool) && (
                        <option value={pool}>{pool}（現在の設定）</option>
                      )}
                      {availablePools.map((availablePool) => (
                        <option key={availablePool.name} value={availablePool.name}>
                          {availablePool.name}
                        </option>
                      ))}
                    </select>
                    {availablePools.length === 0 && (
                      <p className="mt-1 text-xs text-gray-400 dark:text-gray-500">
                        選択可能なPool候補がありません。
                      </p>
                    )}
                  </div>

                  
            </div>}
            {active.slug === 'runtime' && <div className="space-y-5">
              <fieldset className="space-y-2">
                <legend className="text-sm font-medium text-gray-700 dark:text-gray-300">ロール</legend>
                <p className="text-xs text-gray-500 dark:text-gray-400">
                  選択したロールと個別権限を新しく起動するセッションの API 呼び出しに適用します。policy.yaml による制限も適用されます。
                </p>
                {apiRoleLoadError && <Alert tone="warning">ロールの候補を取得できませんでした。</Alert>}
                <input type="search" aria-label="ロールを検索" placeholder="ロールを検索"
                  value={apiRoleSearch} onChange={event => setApiRoleSearch(event.currentTarget.value)}
                  className="w-full rounded-md border border-gray-300 bg-transparent px-3 py-2 text-sm dark:border-gray-600" />
                <div className="max-h-48 space-y-1 overflow-auto">
                  {displayedAPIRoles.map(({ id, label }) => (
                    <label key={id} className="flex items-center gap-2 text-sm">
                      <input type="checkbox" checked={apiTokenRoles.includes(id)} onChange={event => toggleGrant(id, event.currentTarget.checked)} />
                      <span>{label} <code className="text-xs">{id}</code></span>
                    </label>
                  ))}
                </div>
              </fieldset>
              <fieldset className="space-y-2">
                <legend className="text-sm font-medium text-gray-700 dark:text-gray-300">個別権限</legend>
                <p className="text-xs text-gray-500 dark:text-gray-400">ロールと個別権限を合計128件まで選べます。ロールに含まれる権限はここで解除できません。</p>
                <input type="search" aria-label="個別権限を検索" placeholder="権限名または ID で検索"
                  value={permissionSearch} onChange={event => setPermissionSearch(event.currentTarget.value)}
                  className="w-full rounded-md border border-gray-300 bg-transparent px-3 py-2 text-sm dark:border-gray-600" />
                <div className="max-h-48 space-y-1 overflow-auto">
                  {individualPermissions.map(id => (
                    <label key={id} className="flex items-center gap-2 text-sm">
                      <input type="checkbox" checked={apiTokenRoles.includes(id)} onChange={event => toggleGrant(id, event.currentTarget.checked)} />
                      <span className="break-all">{permissionLabels.get(id) ?? id}</span>
                    </label>
                  ))}
                </div>
              </fieldset>
              {scope !== 'team' && <div>
                <label htmlFor="session-profile-authorized-teams" className="block text-sm font-medium text-gray-700 dark:text-gray-300">
                  認可するチーム
                </label>
                <textarea
                  id="session-profile-authorized-teams"
                  value={authorizedTeamIds}
                  onChange={e => { setAuthorizedTeamIds(e.target.value); setDirty(true) }}
                  placeholder={'acme/platform\nacme/infrastructure'}
                  rows={3}
                  className="mt-1 w-full rounded-md border border-gray-300 bg-white p-2 font-mono text-xs text-gray-900 focus:outline-none focus:ring-2 focus:ring-blue-500 dark:border-gray-600 dark:bg-gray-800 dark:text-white"
                />
                <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">
                  1行に1チームを指定します。保存時とセッション起動時に現在のチーム所属を検証し、policy.yaml で許可された API 操作に限って参照できます。
                </p>
              </div>}
              <div>
                <label htmlFor="session-profile-policy-yaml" className="block text-sm font-medium text-gray-700 dark:text-gray-300">
                  ccplant policy.yaml
                </label>
                <textarea
                  id="session-profile-policy-yaml"
                  value={policyYaml}
                  onChange={e => { setPolicyYaml(e.target.value); setDirty(true) }}
                  placeholder={'version: v1\nresources:\n  sessions:\n    read: true\n    update: true\n  notifications:\n    create: true'}
                  rows={10}
                  className="mt-1 w-full rounded-md border border-gray-300 bg-white p-2 font-mono text-xs text-gray-900 focus:outline-none focus:ring-2 focus:ring-blue-500 dark:border-gray-600 dark:bg-gray-800 dark:text-white"
                />
                <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">
                  セッション内の agent が ccplant に対して実行できる操作を resource ごとに create/read/update/delete で明示許可します。未記載の操作は拒否されます。
                </p>
              </div>
              <div>
                <div className="mb-1 flex items-center justify-between gap-2">
                  <label htmlFor="session-profile-command-wrapper" className="block text-sm font-medium text-gray-700 dark:text-gray-300">
                    コマンドラッパー
                  </label>
                  <button
                    type="button"
                    onClick={() => { setCommandWrapperTemplate(value => `${value}${value && !value.endsWith('\n') ? '\n' : ''}exec {{ .Command }}`); setDirty(true) }}
                    className="text-xs text-blue-600 hover:text-blue-700 dark:text-blue-400"
                  >
                    {'{{ .Command }}'} を挿入
                  </button>
                </div>
                <textarea
                  id="session-profile-command-wrapper"
                  value={commandWrapperTemplate}
                  onChange={e => { setCommandWrapperTemplate(e.target.value); setDirty(true) }}
                  placeholder={'#!/bin/sh\nset -eu\nexec env PROFILE=development {{ .Command }}'}
                  rows={7}
                  className="w-full rounded-md border border-gray-300 bg-white p-2 font-mono text-xs text-gray-900 focus:outline-none focus:ring-2 focus:ring-blue-500 dark:border-gray-600 dark:bg-gray-800 dark:text-white"
                />
                <p className="mt-1 text-xs text-gray-500 dark:text-gray-400">
                  Go template として保存され、shell quote 済みの既定コマンドを <code>{'{{ .Command }}'}</code> に1回挿入します。signal を正しく転送するため <code>exec</code> の使用を推奨します。
                </p>
              </div>
            </div>}
            {active.slug === 'sandbox' && <div className="space-y-5">
{/* Network Sandbox */}
                  <div>
                    <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-2">
                      sandbox policy
                    </label>
                    <select
                      value={sandboxPolicyId}
                      onChange={(e) => setSandboxPolicyId(e.target.value)}
                      className="w-full px-2 py-1.5 text-xs border border-gray-300 dark:border-gray-600 rounded focus:outline-none focus:ring-1 focus:ring-blue-500 dark:bg-gray-700 dark:text-white"
                    >
                      <option value="">ポリシーなし（count mode）</option>
                      {sandboxPolicies.map((policy) => (
                        <option key={policy.id} value={policy.id}>
                          {policy.name}{policy.scope === 'team' ? ' [チーム]' : ''}
                        </option>
                      ))}
                    </select>
                    <button
                      type="button"
                      onClick={() => setSandboxEditor({ policy: selectedSandboxPolicy })}
                      className="mt-2 text-sm text-blue-600 underline dark:text-blue-400"
                    >
                      {selectedSandboxPolicy ? '選択中のポリシーを編集' : '新しいポリシーを作成'}
                    </button>
                    {sandboxPolicies.length === 0 && (
                      <p className="mt-1 text-xs text-gray-400 dark:text-gray-500">
                        適用できる sandbox policy がありません。count mode で起動します。
                      </p>
                    )}
                  </div>

                  
            </div>}
            {active.slug === 'docker' && <div className="space-y-5">
{/* Docker in Docker (DinD) */}
                  <div>
                    <label className="flex items-start gap-2 cursor-pointer">
                      <input
                        type="checkbox"
                        checked={dockerEnabled}
                        onChange={(e) => setDockerEnabled(e.target.checked)}
                        className="mt-0.5 h-4 w-4 rounded border-gray-300 dark:border-gray-600 text-blue-600 focus:ring-blue-500 cursor-pointer"
                      />
                      <div>
                        <span className="text-sm font-medium text-gray-700 dark:text-gray-300">
                          Docker in Docker (DinD) を有効にする
                        </span>
                        <p className="text-xs text-gray-500 dark:text-gray-400 mt-0.5">
                          セッション Pod に docker:dind サイドカーを追加し、<code className="px-1 py-0.5 bg-gray-100 dark:bg-gray-700 rounded text-xs">DOCKER_HOST</code> を自動設定します。
                        </p>
                      </div>
                    </label>

                    {dockerEnabled && (
                      <div className="mt-3 ml-6 space-y-3">
                        <div className="flex items-center justify-between">
                          <span className="text-xs font-medium text-gray-600 dark:text-gray-400">認証済みレジストリ（任意）</span>
                          <button
                            type="button"
                            onClick={addDockerRegistry}
                            className="text-xs text-blue-600 dark:text-blue-400 hover:text-blue-700"
                          >
                            + 追加
                          </button>
                        </div>
                        {dockerRegistries.length === 0 && (
                          <p className="text-xs text-gray-400 dark:text-gray-500">
                            認証不要な場合は追加不要です。
                          </p>
                        )}
                        {dockerRegistries.map((registry, index) => (
                          <div key={index} className="border border-gray-200 dark:border-gray-600 rounded-lg p-3 space-y-2">
                            <div className="flex items-center justify-between">
                              <span className="text-xs font-medium text-gray-600 dark:text-gray-400">レジストリ #{index + 1}</span>
                              <button
                                type="button"
                                onClick={() => removeDockerRegistry(index)}
                                className="text-xs text-red-500 hover:text-red-600"
                              >
                                削除
                              </button>
                            </div>
                            <div>
                              <label className="block text-xs text-gray-500 dark:text-gray-400 mb-1">サーバー（空 = Docker Hub）</label>
                              <input
                                type="text"
                                value={registry.server}
                                onChange={e => updateDockerRegistry(index, 'server', e.target.value)}
                                placeholder="ghcr.io"
                                className="w-full px-2 py-1.5 text-xs border border-gray-300 dark:border-gray-600 rounded focus:outline-none focus:ring-1 focus:ring-blue-500 dark:bg-gray-700 dark:text-white"
                              />
                            </div>
                            <div className="flex items-center gap-2">
                              <input
                                type="checkbox"
                                id={`insecure-${index}`}
                                checked={registry.insecure}
                                onChange={e => updateDockerRegistry(index, 'insecure', e.target.checked)}
                                className="w-3 h-3 rounded"
                              />
                              <label htmlFor={`insecure-${index}`} className="text-xs text-gray-500 dark:text-gray-400">HTTP（insecure）レジストリ</label>
                            </div>
                            <div>
                              <label className="block text-xs text-gray-500 dark:text-gray-400 mb-1">K8s Secret 名（docker config JSON）</label>
                              <input
                                type="text"
                                value={registry.secretName}
                                onChange={e => updateDockerRegistry(index, 'secretName', e.target.value)}
                                placeholder="my-registry-secret"
                                className="w-full px-2 py-1.5 text-xs border border-gray-300 dark:border-gray-600 rounded focus:outline-none focus:ring-1 focus:ring-blue-500 dark:bg-gray-700 dark:text-white"
                              />
                            </div>
                            {!registry.secretName && (
                              <>
                                <div>
                                  <label className="block text-xs text-gray-500 dark:text-gray-400 mb-1">ユーザー名</label>
                                  <input
                                    type="text"
                                    value={registry.username}
                                    onChange={e => updateDockerRegistry(index, 'username', e.target.value)}
                                    placeholder="myuser"
                                    className="w-full px-2 py-1.5 text-xs border border-gray-300 dark:border-gray-600 rounded focus:outline-none focus:ring-1 focus:ring-blue-500 dark:bg-gray-700 dark:text-white"
                                  />
                                </div>
                                <div>
                                  <label className="block text-xs text-gray-500 dark:text-gray-400 mb-1">パスワード / アクセストークン</label>
                                  <input
                                    type="password"
                                    value={registry.password}
                                    onChange={e => updateDockerRegistry(index, 'password', e.target.value)}
                                    placeholder="••••••••"
                                    className="w-full px-2 py-1.5 text-xs border border-gray-300 dark:border-gray-600 rounded focus:outline-none focus:ring-1 focus:ring-blue-500 dark:bg-gray-700 dark:text-white"
                                  />
                                </div>
                              </>
                            )}
                          </div>
                        ))}
                      </div>
                    )}
                  </div>

                  
            </div>}
            {active.slug === 'lifecycle' && <div className="space-y-5">
{/* セッション TTL */}
                  <div>
                    <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">
                      セッション自動削除 TTL
                    </label>
                    <p className="text-xs text-gray-500 dark:text-gray-400 mb-2">
                      処理が終了してからこの時間が経過するとセッションを自動削除します。実行中は削除されず、次の処理が終了すると再計測します。例: <code className="px-1 py-0.5 bg-gray-100 dark:bg-gray-700 rounded">24h</code>、<code className="px-1 py-0.5 bg-gray-100 dark:bg-gray-700 rounded">168h</code>（空欄 = 自動削除なし / グローバル設定に従う）
                    </p>
                    <input
                      type="text"
                      value={sessionTTL}
                      onChange={e => setSessionTTL(e.target.value)}
                      placeholder="例: 24h、72h、168h"
                      className="w-full px-3 py-2 text-sm border border-gray-300 dark:border-gray-600 rounded-lg focus:outline-none focus:ring-2 focus:ring-blue-500 dark:bg-gray-700 dark:text-white"
                    />
                  </div>

                  
            </div>}
            </fieldset>
            <div className="sticky bottom-0 z-30 -mx-4 mt-8 border-t border-gray-200 bg-white/90 px-4 py-3 backdrop-blur dark:border-gray-700 dark:bg-gray-900/90">
              <div className="flex flex-wrap items-center justify-end gap-3">
                {dirty && <span role="status" className="mr-auto text-sm text-amber-600 dark:text-amber-400">未保存の変更があります</span>}
                <button type="button" disabled={isSubmitting || !dirty} onClick={() => setResetKey(key => key + 1)} className="rounded-md border px-4 py-1.5 text-sm disabled:opacity-50">破棄</button>
                <button type="submit" disabled={isSubmitting} className="rounded-md bg-blue-600 px-5 py-1.5 text-sm font-semibold text-white hover:bg-blue-700 disabled:opacity-50">{isSubmitting ? '保存中...' : isEditing ? '保存' : '作成'}</button>
              </div>
            </div>
          </form>
        </div>
      </div>
      <dialog ref={secretDialog} aria-labelledby="profile-secret-dialog-title"
        onCancel={event => { if (creatingSecret) event.preventDefault() }}
        onClose={() => { setSecretDraft({}); setSecretError('') }}
        className="m-auto max-h-[90dvh] w-[calc(100%-2rem)] max-w-lg overflow-y-auto rounded-xl bg-white p-6 text-gray-900 backdrop:bg-black/50 dark:bg-gray-900 dark:text-white">
        <h2 id="profile-secret-dialog-title" className="mb-4 text-lg font-semibold">
          {secretKind === 'slack' ? 'Slackbot トークンのシークレットを新規作成' : '互換 API シークレットを新規作成'}
        </h2>
        <form onSubmit={createProfileSecret}>
          <fieldset disabled={creatingSecret} className="space-y-3">
            <ProfileSecretField label="シークレット名（任意）" field="name" values={secretDraft} onChange={setSecretDraft} />
            {secretKind === 'slack'
              ? <ProfileSecretField label="Slack Bot User OAuth Token" field="bot_token" type="password" required values={secretDraft} onChange={setSecretDraft} />
              : <>
                <ProfileSecretField label="Base URL" field="base_url" type="url" required values={secretDraft} onChange={setSecretDraft} />
                <ProfileSecretField label="API キー" field="api_key" type="password" required values={secretDraft} onChange={setSecretDraft} />
                <details className="space-y-2">
                  <summary className="cursor-pointer text-sm">エージェント別の API パス（任意）</summary>
                  {Object.entries(compatibleAPILabels).map(([agent, label]) =>
                    <ProfileSecretField key={agent} label={label + ' API パス'} field={agent + '_endpoint_path'} values={secretDraft} onChange={setSecretDraft} />
                  )}
                </details>
              </>}
            {secretError && <p role="alert" className="text-sm text-red-600 dark:text-red-400">{secretError}</p>}
            <div className="flex justify-end gap-3">
              <button type="button" onClick={() => secretDialog.current?.close()} className="rounded-md border px-3 py-2 text-sm">キャンセル</button>
              <button type="submit" className="rounded-md bg-blue-600 px-4 py-2 text-sm font-medium text-white">シークレットを作成</button>
            </div>
          </fieldset>
        </form>
      </dialog>
      {sandboxEditor && (
        <dialog
          ref={sandboxDialogRef}
          aria-label="サンドボックスポリシー"
          onClose={() => setSandboxEditor(null)}
          className="m-auto max-h-[90dvh] w-[calc(100%_-_2rem)] max-w-4xl overflow-y-auto rounded-xl bg-gray-50 p-4 text-gray-900 backdrop:bg-black/50 sm:p-6 dark:bg-gray-900 dark:text-white"
        >
          {sandboxEditor.policy && (
            <p className="mb-4 text-sm text-gray-500 dark:text-gray-400">
              変更はこのポリシーを利用するすべてのプロファイルに反映されます。
            </p>
          )}
          <SandboxPolicySettingsPanel
            editing={sandboxEditor.policy}
            scope={scope ? { scope, team_id: teamId } : getScopeParams()}
            onClose={() => sandboxDialogRef.current?.close()}
            onSuccess={policy => {
              setSandboxPolicies(current => current.some(item => item.id === policy.id)
                ? current.map(item => item.id === policy.id ? policy : item)
                : [...current, policy])
              if (!sandboxEditor.policy) {
                setSandboxPolicyId(policy.id)
                setDirty(true)
              }
              setSandboxEditor(current => current === sandboxEditor ? null : current)
            }}
          />
        </dialog>
      )}
      {drawerOpen && <div className="fixed inset-0 z-50 md:hidden" role="dialog" aria-modal="true" aria-label="設定項目">
        <button type="button" className="absolute inset-0 bg-black/40" aria-label="設定項目を閉じる" onClick={() => setDrawerOpen(false)} />
        <div className="absolute inset-y-0 left-0 w-72 overflow-y-auto bg-white p-4 dark:bg-gray-900">
          <button type="button" autoFocus aria-label="閉じる" className="mb-2 p-2" onClick={() => setDrawerOpen(false)}><X className="h-5 w-5" /></button>{nav}
        </div>
      </div>}
    </main>
  )
}

function compatibleAPISecretValues(draft: Record<string, string>) {
  let baseURL = draft.base_url?.trim() ?? ''
  const apiKey = draft.api_key ?? ''
  if (!baseURL || !apiKey.trim()) {
    throw new Error('ベース URL と API キーを入力してください')
  }
  const parsed = URL.canParse(baseURL) ? new URL(baseURL) : null
  if (!parsed || !['http:', 'https:'].includes(parsed.protocol) || parsed.username || parsed.password || /[?#]/.test(baseURL)) {
    throw new Error('ベース URL には認証情報・クエリ・フラグメントを含まない HTTP(S) URL を入力してください')
  }

  const pathname = parsed.pathname.replace(/\/+$/, '')
  const endpoints = { codex: '/responses', claude: '/messages', pi: '/chat/completions' }
  const values: Record<string, string> = { api_key: apiKey }
  for (const [agent, endpoint] of Object.entries(endpoints)) {
    const field = agent + '_endpoint_path'
    let path = draft[field]?.trim() ?? ''
    if (pathname.endsWith(endpoint)) {
      if (path) throw new Error('ベース URL に API パスが含まれています。API パス欄と分けて入力してください')
      path = endpoint
      parsed.pathname = pathname.slice(0, -endpoint.length)
      baseURL = parsed.toString().replace(/\/+$/, '')
    }
    if (path && (!path.startsWith('/') || path.includes('//') || /[\\%?#\s]/.test(path) || path.split('/').some(segment => segment === '.' || segment === '..'))) {
      throw new Error('API パスは / から始まるパスを指定してください')
    }
    if (path) values[field] = path
  }
  if (/\/(responses|chat\/completions|messages(\/count_tokens)?)\/*$/.test(parsed.pathname)) {
    throw new Error('ベース URL に API パスが含まれています。API パス欄と分けて入力してください')
  }
  values.base_url = baseURL
  return values
}

function ProfileSecretField({ label, field, type = 'text', required, values, onChange }: {
  label: string
  field: string
  type?: 'text' | 'password' | 'url'
  required?: boolean
  values: Record<string, string>
  onChange: (values: Record<string, string>) => void
}) {
  return <label className="block text-sm">{label}
    <input type={type} required={required} autoComplete={type === 'password' ? 'new-password' : undefined} value={values[field] ?? ''}
      onChange={e => onChange({ ...values, [field]: e.target.value })}
      className="w-full rounded-lg border px-3 py-2 text-sm dark:bg-gray-700 dark:text-white" />
  </label>
}
