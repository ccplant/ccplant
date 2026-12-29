import type { Workspace } from '@/types/agentapi'
import type { AddonCatalogEntry, AddonRequestMessage, AddonTagPolicy } from '@/types/addon'
import type { CreateScheduleRequest, Schedule, ScheduleListResponse } from '@/types/schedule'
import type { CreateWebhookRequest, Webhook, WebhookListResponse } from '@/types/webhook'
import type { SessionProfile, SessionProfileListParams, SessionProfileListResponse } from '@/types/session_profile'

const ADDON_LABEL = 'ccplant.io/addon'
const INSTANCE_LABEL = 'ccplant.io/addon-instance'
const COMPONENT_LABEL = 'ccplant.io/addon-component'
const COMPONENT_PATTERN = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/
const REQUEST_ID_PATTERN = /^[A-Za-z0-9._:-]{1,128}$/
const ADDON_NAME_PATTERN = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/
const ACTION_PATTERN = /^[a-z]+(?:\.[a-z]+)*$/
const RESOURCE_ID_PATTERN = /^[A-Za-z0-9_-]{1,256}$/
const MAX_MESSAGE_BYTES = 128 * 1024
const RESERVED_ADDON_LABELS = new Set([ADDON_LABEL, INSTANCE_LABEL, COMPONENT_LABEL])

type AddonAPI = {
  getSchedules(params?: { scope?: 'user' | 'team'; team_id?: string; labels?: Record<string, string> }): Promise<ScheduleListResponse>
  getSchedule(id: string): Promise<Schedule>
  getUserInfo(): Promise<{ principal_id: string }>
  getSessionAccess(id: string): Promise<{ mode: string }>
  triggerSchedule(id: string): Promise<{ session_id: string }>
  createSchedule(input: CreateScheduleRequest): Promise<Schedule>
  deleteSchedule(id: string): Promise<void>
  getWebhooks(params?: { scope?: 'user' | 'team'; team_id?: string; labels?: Record<string, string> }): Promise<WebhookListResponse>
  getWebhook(id: string): Promise<Webhook>
  createWebhook(input: CreateWebhookRequest): Promise<Webhook>
  deleteWebhook(id: string): Promise<void>
  getSessionProfiles(params?: SessionProfileListParams): Promise<SessionProfileListResponse>
  listWorkspaces(): Promise<{ workspaces: Workspace[] }>
}

export type AddonBrokerOptions = {
  addon: AddonCatalogEntry
  api: AddonAPI
  confirm: (message: string) => boolean | Promise<boolean>
  openSessionChat: (sessionID: string) => void
  onGeneratedSecret?: (resource: { type: 'webhook'; id: string; name: string; secret: string }) => void
  now?: () => number
}

export class AddonBrokerError extends Error {
  constructor(public readonly code: string, message: string) {
    super(message)
  }
}

function object(value: unknown): Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new AddonBrokerError('invalid_payload', 'payload must be an object')
  return value as Record<string, unknown>
}

function string(value: unknown, field: string, max = 256): string {
  if (typeof value !== 'string' || value.length === 0 || value.length > max) throw new AddonBrokerError('invalid_payload', `${field} is invalid`)
  return value
}

function optionalString(value: unknown, field: string, max = 2048): string | undefined {
  if (value === undefined) return undefined
  return string(value, field, max)
}

function stringArray(value: unknown, field: string): string[] | undefined {
  if (value === undefined) return undefined
  if (!Array.isArray(value) || value.length > 100) throw new AddonBrokerError('invalid_payload', `${field} is invalid`)
  return value.map((item) => string(item, field, 512))
}

function scopePayload(payload: Record<string, unknown>): { scope?: 'user' | 'team'; team_id?: string } {
  const scope = payload.scope
  if (scope !== undefined && scope !== 'user' && scope !== 'team') throw new AddonBrokerError('invalid_payload', 'scope is invalid')
  const teamID = optionalString(payload.team_id, 'team_id')
  if (scope === 'team' && !teamID) throw new AddonBrokerError('invalid_payload', 'team_id is required for team scope')
  return { scope, team_id: teamID }
}

function safeLabels(input: unknown): Record<string, string> {
  if (input === undefined) return {}
  const source = object(input)
  if (Object.keys(source).length > 24) throw new AddonBrokerError('invalid_payload', 'too many labels')
  const result: Record<string, string> = {}
  for (const [key, value] of Object.entries(source)) {
    if (key.startsWith('ccplant.io/')) continue
    if (!/^[A-Za-z0-9][A-Za-z0-9._/-]{0,126}[A-Za-z0-9]$|^[A-Za-z0-9]$/.test(key) || typeof value !== 'string' || value.length > 256 || /[\0\r\n]/.test(value)) {
      throw new AddonBrokerError('invalid_payload', `label ${key} is invalid`)
    }
    result[key] = value
  }
  return result
}

function safeSessionConfig(input: unknown): CreateScheduleRequest['session_config'] {
  if (input === undefined) return undefined
  const source = object(input)
  if ('environment' in source || 'github_token' in source) throw new AddonBrokerError('secret_forbidden', 'addon messages cannot contain secrets')
  const params = source.params === undefined ? undefined : object(source.params)
  if (params && ('github_token' in params || 'docker' in params)) throw new AddonBrokerError('secret_forbidden', 'addon messages cannot contain credentials')
  return {
    tags: safeLabels(source.tags),
    params: params ? {
      message: optionalString(params.message, 'params.message', 32_768),
      model: optionalString(params.model, 'params.model'),
      oneshot: typeof params.oneshot === 'boolean' ? params.oneshot : undefined,
    } : undefined,
    reuse_session: typeof source.reuse_session === 'boolean' ? source.reuse_session : undefined,
    reuse_message: optionalString(source.reuse_message, 'reuse_message', 32_768),
    session_profile_id: optionalString(source.session_profile_id, 'session_profile_id'),
  }
}

function matchesRequiredTags(tags: Record<string, string> | undefined, policy: AddonTagPolicy | undefined): boolean {
  return Object.entries(policy?.required || {}).every(([key, value]) => tags?.[key] === value)
}

function sanitizeTags(tags: Record<string, string> | undefined, policy: AddonTagPolicy | undefined): Record<string, string> | undefined {
  if (!tags || !policy) return tags
  const visible = new Set(policy.visible_keys || [])
  return Object.fromEntries(Object.entries(tags).filter(([key]) => RESERVED_ADDON_LABELS.has(key) || visible.has(key)))
}

function sanitizeSchedule(schedule: Schedule, policy?: AddonTagPolicy) {
  return {
    id: schedule.id, name: schedule.name, status: schedule.status, scheduled_at: schedule.scheduled_at,
    cron_expr: schedule.cron_expr, timezone: schedule.timezone, next_execution_at: schedule.next_execution_at,
    scope: schedule.scope, team_id: schedule.team_id, labels: sanitizeTags(schedule.labels, policy), created_at: schedule.created_at, updated_at: schedule.updated_at,
  }
}

function sanitizeWebhook(webhook: Webhook, policy?: AddonTagPolicy) {
  return {
    id: webhook.id, name: webhook.name, status: webhook.status, type: webhook.type,
    webhook_url: webhook.webhook_url, has_secret: webhook.has_secret, scope: webhook.scope,
    team_id: webhook.team_id, labels: sanitizeTags(webhook.labels, policy), created_at: webhook.created_at, updated_at: webhook.updated_at,
  }
}

function sanitizeWorkspace(workspace: Workspace, policy?: AddonTagPolicy) {
  return {
    id: workspace.id, name: workspace.name, description: workspace.description, scope: workspace.scope,
    team_id: workspace.team_id, status: workspace.status, tags: sanitizeTags(workspace.tags, policy), created_at: workspace.created_at,
  }
}

function sanitizeSessionProfile(profile: SessionProfile) {
  return {
    id: profile.id,
    name: profile.name,
    description: profile.description,
    scope: profile.scope,
    team_id: profile.team_id,
    is_default: profile.is_default,
  }
}

export function isAddonRequestMessage(value: unknown): value is AddonRequestMessage {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return false
  const message = value as Record<string, unknown>
  const shapeIsValid = message.version === 1
    && typeof message.addon === 'string' && ADDON_NAME_PATTERN.test(message.addon)
    && typeof message.action === 'string' && message.action.length <= 128 && ACTION_PATTERN.test(message.action)
    && typeof message.request_id === 'string'
    && REQUEST_ID_PATTERN.test(message.request_id)
  if (!shapeIsValid) return false
  try {
    return JSON.stringify(value).length <= MAX_MESSAGE_BYTES
  } catch {
    return false
  }
}

export class AddonCapabilityBroker {
  private readonly instanceIDs = new Set<string>()
  private readonly openingChats = new Map<string, Promise<{ opened: true }>>()
  private readonly timestamps: number[] = []
  private readonly capabilities: Set<string>
  private readonly now: () => number

  constructor(private readonly options: AddonBrokerOptions) {
    this.capabilities = new Set(options.addon.capabilities)
    this.now = options.now || Date.now
  }

  private allow(capability: string) {
    if (!this.capabilities.has(capability)) throw new AddonBrokerError('capability_denied', `${capability} is not granted`)
  }

  private rateLimit() {
    const threshold = this.now() - 60_000
    while (this.timestamps.length && this.timestamps[0] < threshold) this.timestamps.shift()
    if (this.timestamps.length >= 60) throw new AddonBrokerError('rate_limited', 'addon request rate exceeded')
    this.timestamps.push(this.now())
  }

  private composition(payload: Record<string, unknown>) {
    const instanceID = string(payload.instance_id, 'instance_id', 64)
    if (!this.instanceIDs.has(instanceID)) throw new AddonBrokerError('invalid_instance', 'instance_id was not issued by this broker')
    const component = string(payload.component, 'component', 64)
    if (!COMPONENT_PATTERN.test(component)) throw new AddonBrokerError('invalid_payload', 'component is invalid')
    return { instanceID, component }
  }

	private scope(payload: Record<string, unknown>): { scope?: 'user' | 'team'; team_id?: string } {
		if (this.options.addon.scope !== 'team') return scopePayload(payload)
		const teamID = this.options.addon.team_id
		if (!teamID) throw new AddonBrokerError('scope_boundary', 'team addon is missing its trusted team identity')
		if ((payload.scope !== undefined && payload.scope !== 'team') || (payload.team_id !== undefined && payload.team_id !== teamID)) {
			throw new AddonBrokerError('scope_boundary', 'team addon cannot select another ownership scope')
		}
		return { scope: 'team', team_id: teamID }
	}

  private owns(resource: { labels?: Record<string, string>; scope?: string; team_id?: string }): boolean {
		if (resource.labels?.[ADDON_LABEL] !== this.options.addon.name) return false
		if (!matchesRequiredTags(resource.labels, this.options.addon.tag_policy)) return false
		if (this.options.addon.scope !== 'team') return true
		return resource.scope === 'team' && resource.team_id === this.options.addon.team_id
	}

  private labels(input: unknown): Record<string, string> {
    const labels = safeLabels(input)
    const policy = this.options.addon.tag_policy
    if (!policy) return labels
    const visible = new Set(policy.visible_keys || [])
    for (const key of Object.keys(labels)) {
      if (!visible.has(key)) throw new AddonBrokerError('tag_denied', `tag ${key} is not granted`)
    }
    return { ...labels, ...(policy.required || {}) }
  }

  private openChat(payload: Record<string, unknown>) {
    this.allow('schedules.openchat')
    this.allow('schedules.read')
    if (this.options.addon.scope !== 'operator') throw new AddonBrokerError('scope_boundary', 'operator registration required')
    const id = string(payload.id, 'id')
    if (!RESOURCE_ID_PATTERN.test(id) || Object.keys(payload).some(key => key !== 'id' && key !== 'start')
      || (payload.start !== undefined && typeof payload.start !== 'boolean')) {
      throw new AddonBrokerError('invalid_payload', 'expected a schedule id and optional start flag')
    }
    const start = payload.start === true
    if (start) this.allow('schedules.create')

    // A manual trigger sends a message even on reuse. Coalesce concurrent request IDs.
    const pending = this.openingChats.get(id)
    if (pending) return pending
    const opening = this.openScheduleChat(id, start).catch((error) => {
      if (error instanceof AddonBrokerError) throw error
      // Native errors can include session IDs, prompts or other private details.
      throw new AddonBrokerError('request_failed', 'could not open the schedule chat')
    }).finally(() => this.openingChats.delete(id))
    this.openingChats.set(id, opening)
    return opening
  }

  private async openScheduleChat(id: string, start: boolean) {
    const { api, confirm, openSessionChat } = this.options
    const [schedule, user] = await Promise.all([api.getSchedule(id), api.getUserInfo()])
    if (schedule.id !== id || !this.owns(schedule) || schedule.scope !== 'user' || schedule.team_id
      || !user.principal_id || user.principal_id === 'anonymous' || schedule.user_id !== user.principal_id
      || schedule.session_config?.reuse_session !== true) {
      throw new AddonBrokerError('resource_boundary', 'expected a personal reusable schedule owned by this addon')
    }

    const latest = [schedule.last_execution, ...(schedule.execution_history ?? []).slice().reverse()]
      .find(record => record?.status === 'success' && record.session_id)
    const checkAccess = async (sessionID: string) => {
      if (!sessionID || !RESOURCE_ID_PATTERN.test(sessionID) || (await api.getSessionAccess(sessionID)).mode !== 'direct') {
        throw new AddonBrokerError('access_denied', 'direct chat access required')
      }
    }
    let sessionID = latest?.session_id
    if (sessionID) {
      try {
        await checkAccess(sessionID)
      } catch (error) {
        // A deleted session can be replaced, but never restart on access or transport errors.
        if (!(error && typeof error === 'object' && 'status' in error && error.status === 404)) throw error
        sessionID = undefined
      }
    }
    if (!sessionID) {
      if (schedule.status === 'completed') {
        throw new AddonBrokerError('chat_ended', 'schedule completed without an available chat')
      }
      // One-shot schedules are claimed by the worker. A parallel manual trigger could deliver twice.
      if (!start || schedule.status !== 'active' || !schedule.cron_expr) {
        throw new AddonBrokerError('chat_unavailable', 'no available chat')
      }
      if (!await confirm(`「${schedule.name}」を今すぐ実行してチャットを開きますか？\n既存のセッションがあればメッセージを送信します。利用料が発生する場合があります。`)) {
        throw new AddonBrokerError('cancelled', 'schedule start was cancelled')
      }
      sessionID = (await api.triggerSchedule(id)).session_id
      await checkAccess(sessionID)
    }
    openSessionChat(sessionID)
    return { opened: true } as const
  }

  async request(message: AddonRequestMessage): Promise<unknown> {
    if (message.addon !== this.options.addon.name) throw new AddonBrokerError('addon_mismatch', 'addon identity does not match this shell')
    this.rateLimit()
    if (message.action === 'instance.start') {
      const instanceID = crypto.randomUUID()
      if (this.instanceIDs.size >= 128) {
        const oldest = this.instanceIDs.values().next().value
        if (oldest) this.instanceIDs.delete(oldest)
      }
      this.instanceIDs.add(instanceID)
      return { instance_id: instanceID }
    }

    const payload = object(message.payload)
    const labels = { ...(this.options.addon.tag_policy?.required || {}), [ADDON_LABEL]: this.options.addon.name }
    switch (message.action) {
      case 'schedules.openchat':
        return this.openChat(payload)
      case 'schedules.list': {
        this.allow('schedules.read')
		const scope = this.scope(payload)
		const result = await this.options.api.getSchedules({ ...scope, labels })
		return { schedules: result.schedules.filter((item) => this.owns(item)).map((item) => sanitizeSchedule(item, this.options.addon.tag_policy)) }
      }
      case 'schedules.create': {
        this.allow('schedules.create')
        const { instanceID, component } = this.composition(payload)
        const resource = object(payload.resource)
		const scope = this.scope(resource)
        const input: CreateScheduleRequest = {
          name: string(resource.name, 'name'), scheduled_at: optionalString(resource.scheduled_at, 'scheduled_at'),
          cron_expr: optionalString(resource.cron_expr, 'cron_expr'), timezone: optionalString(resource.timezone, 'timezone'),
          session_config: safeSessionConfig(resource.session_config), ...scope,
          labels: { ...this.labels(resource.labels), ...labels, [INSTANCE_LABEL]: instanceID, [COMPONENT_LABEL]: component },
        }
        if (!input.scheduled_at && !input.cron_expr) throw new AddonBrokerError('invalid_payload', 'scheduled_at or cron_expr is required')
        return sanitizeSchedule(await this.options.api.createSchedule(input), this.options.addon.tag_policy)
      }
      case 'schedules.delete': {
        this.allow('schedules.delete')
        const id = string(payload.id, 'id')
        const existing = await this.options.api.getSchedule(id)
		if (!this.owns(existing)) throw new AddonBrokerError('resource_boundary', 'resource is not owned by this addon registration')
        if (!await this.options.confirm(`Delete schedule “${existing.name}”?`)) throw new AddonBrokerError('cancelled', 'deletion was cancelled')
        await this.options.api.deleteSchedule(id)
        return { id }
      }
      case 'webhooks.list': {
        this.allow('webhooks.read')
		const scope = this.scope(payload)
		const result = await this.options.api.getWebhooks({ ...scope, labels })
		return { webhooks: result.webhooks.filter((item) => this.owns(item)).map((item) => sanitizeWebhook(item, this.options.addon.tag_policy)) }
      }
      case 'webhooks.create': {
        this.allow('webhooks.create')
        const { instanceID, component } = this.composition(payload)
        const resource = object(payload.resource)
        if ('secret' in resource) throw new AddonBrokerError('secret_forbidden', 'addon messages cannot contain webhook secrets')
		const scope = this.scope(resource)
        const triggerValues = resource.triggers
        if (!Array.isArray(triggerValues) || triggerValues.length === 0 || triggerValues.length > 20) throw new AddonBrokerError('invalid_payload', 'triggers are required')
        const triggers = triggerValues.map((value, index) => {
          const trigger = object(value)
          const conditions = object(trigger.conditions)
          const github = conditions.github === undefined ? undefined : object(conditions.github)
          return {
            name: string(trigger.name, `triggers[${index}].name`), priority: typeof trigger.priority === 'number' ? trigger.priority : 0,
            enabled: trigger.enabled !== false, stop_on_match: trigger.stop_on_match === true,
            conditions: {
              go_template: optionalString(conditions.go_template, 'go_template', 32_768),
              github: github ? {
                events: stringArray(github.events, 'events'), actions: stringArray(github.actions, 'actions'),
                branches: stringArray(github.branches, 'branches'), repositories: stringArray(github.repositories, 'repositories'),
                labels: stringArray(github.labels, 'labels'), paths: stringArray(github.paths, 'paths'),
                base_branches: stringArray(github.base_branches, 'base_branches'),
                draft: typeof github.draft === 'boolean' ? github.draft : undefined,
                sender: stringArray(github.sender, 'sender'),
              } : undefined,
            },
            session_config: safeSessionConfig(trigger.session_config),
          }
        })
        const githubValue = resource.github === undefined ? undefined : object(resource.github)
        const created = await this.options.api.createWebhook({
          name: string(resource.name, 'name'), type: resource.type === 'custom' ? 'custom' : 'github', ...scope,
          signature_header: optionalString(resource.signature_header, 'signature_header'),
          signature_type: resource.signature_type === 'static' ? 'static' : resource.signature_type === 'hmac' ? 'hmac' : undefined,
          signature_prefix: optionalString(resource.signature_prefix, 'signature_prefix'),
          github: githubValue ? {
            enterprise_url: optionalString(githubValue.enterprise_url, 'enterprise_url'),
            allowed_events: stringArray(githubValue.allowed_events, 'allowed_events'),
            allowed_repositories: stringArray(githubValue.allowed_repositories, 'allowed_repositories'),
          } : undefined,
          triggers, session_config: safeSessionConfig(resource.session_config),
          labels: { ...this.labels(resource.labels), ...labels, [INSTANCE_LABEL]: instanceID, [COMPONENT_LABEL]: component },
        })
        if (created.secret) this.options.onGeneratedSecret?.({ type: 'webhook', id: created.id, name: created.name, secret: created.secret })
        return sanitizeWebhook(created, this.options.addon.tag_policy)
      }
      case 'webhooks.delete': {
        this.allow('webhooks.delete')
        const id = string(payload.id, 'id')
        const existing = await this.options.api.getWebhook(id)
		if (!this.owns(existing)) throw new AddonBrokerError('resource_boundary', 'resource is not owned by this addon registration')
        if (!await this.options.confirm(`Delete webhook “${existing.name}”?`)) throw new AddonBrokerError('cancelled', 'deletion was cancelled')
        await this.options.api.deleteWebhook(id)
        return { id }
      }
      case 'workspaces.list': {
        this.allow('workspaces.read')
        const result = await this.options.api.listWorkspaces()
		const workspaces = this.options.addon.scope === 'team'
			? result.workspaces.filter((item) => item.scope === 'team' && item.team_id === this.options.addon.team_id)
			: result.workspaces
		return { workspaces: workspaces.filter((item) => matchesRequiredTags(item.tags, this.options.addon.tag_policy)).map((item) => sanitizeWorkspace(item, this.options.addon.tag_policy)) }
      }
      case 'profiles.list': {
        this.allow('session-profiles.read')
        const scope = this.scope(payload)
        const result = await this.options.api.getSessionProfiles(scope)
        const profiles = this.options.addon.scope === 'team'
          ? result.session_profiles.filter((item) => item.scope === 'team' && item.team_id === this.options.addon.team_id)
          : result.session_profiles
        return { session_profiles: profiles.map(sanitizeSessionProfile) }
      }
      default:
        throw new AddonBrokerError('unknown_action', 'action is not supported')
    }
  }
}
