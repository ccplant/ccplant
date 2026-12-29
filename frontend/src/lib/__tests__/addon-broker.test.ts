import { describe, expect, it, vi } from 'vitest'
import { AddonBrokerError, AddonCapabilityBroker, isAddonRequestMessage } from '../addon-broker'
import type { AddonCatalogEntry, AddonRequestMessage } from '@/types/addon'

const addon: AddonCatalogEntry = {
  name: 'review', display_name: 'Review', ui_origin: 'https://review.addons.example.net',
  entry_url: '/addons/review', access: 'authenticated',
  capabilities: ['schedules.read', 'schedules.create', 'schedules.delete', 'webhooks.create'],
}

function message(action: string, payload?: unknown): AddonRequestMessage {
  return { version: 1, addon: 'review', request_id: crypto.randomUUID(), action, payload }
}

function setup(catalogAddon: AddonCatalogEntry = addon) {
  const api = {
    getSchedules: vi.fn().mockResolvedValue({ schedules: [] }),
    getSchedule: vi.fn(), createSchedule: vi.fn(), deleteSchedule: vi.fn(),
    getUserInfo: vi.fn().mockResolvedValue({ principal_id: 'owner' }),
    getSessionAccess: vi.fn().mockResolvedValue({ mode: 'direct' }),
    triggerSchedule: vi.fn().mockResolvedValue({ session_id: 'new-chat' }),
    getWebhooks: vi.fn().mockResolvedValue({ webhooks: [] }),
    getWebhook: vi.fn(), createWebhook: vi.fn(), deleteWebhook: vi.fn(),
    getSessionProfiles: vi.fn().mockResolvedValue({ session_profiles: [] }),
    listWorkspaces: vi.fn().mockResolvedValue({ workspaces: [] }),
  }
  const confirm = vi.fn(() => true)
  const openSessionChat = vi.fn()
  const broker = new AddonCapabilityBroker({ addon: catalogAddon, api, confirm, openSessionChat })
  return { api, broker, confirm, openSessionChat }
}

describe('schedules.openchat', () => {
  const registration: AddonCatalogEntry = {
    ...addon, scope: 'operator', capabilities: ['schedules.openchat', 'schedules.read', 'schedules.create'],
    tag_policy: { required: { purpose: 'assistant' } },
  }
  const schedule = {
    id: 's1', name: 'Assistant', scope: 'user', user_id: 'owner', status: 'active', cron_expr: '0 9 * * 1-5',
    labels: { 'ccplant.io/addon': addon.name, purpose: 'assistant' },
    session_config: { reuse_session: true },
  }
  const open = (start = false) => message('schedules.openchat', start ? { id: 's1', start } : { id: 's1' })

  it('starts only on confirmation and coalesces concurrent launches with different request IDs', async () => {
    const { api, broker, confirm, openSessionChat } = setup(registration)
    api.getSchedule.mockResolvedValue(schedule)
    await expect(broker.request(open())).rejects.toMatchObject({ code: 'chat_unavailable' })
    expect(confirm).not.toHaveBeenCalled()
    expect(api.triggerSchedule).not.toHaveBeenCalled()
    const results = await Promise.all([broker.request(open(true)), broker.request(open(true))])
    expect(confirm).toHaveBeenCalledOnce()
    expect(api.triggerSchedule).toHaveBeenCalledOnce()
    expect(api.triggerSchedule).toHaveBeenCalledWith('s1')
    expect(api.getSessionAccess).toHaveBeenCalledWith('new-chat')
    expect(openSessionChat).toHaveBeenCalledOnce()
    expect(openSessionChat).toHaveBeenCalledWith('new-chat')
    expect(results).toEqual([{ opened: true }, { opened: true }])
  })

  it('opens the latest success on a paused schedule without triggering or revealing its session ID', async () => {
    const { api, broker, confirm, openSessionChat } = setup(registration)
    api.getSchedule.mockResolvedValue({
      ...schedule, status: 'paused', last_execution: { status: 'failed', session_id: 'failed' },
      execution_history: [{ status: 'success', session_id: 'older' }, { status: 'success', session_id: 'latest' }],
    })
    await expect(broker.request(open(true))).resolves.toEqual({ opened: true })
    expect(openSessionChat).toHaveBeenCalledWith('latest')
    expect(confirm).not.toHaveBeenCalled()
    expect(api.triggerSchedule).not.toHaveBeenCalled()
  })

  it('leaves one-shot execution to the worker and opens it after completion', async () => {
    const { api, broker, confirm, openSessionChat } = setup(registration)
    const once = { ...schedule, cron_expr: undefined, scheduled_at: '2026-12-29T00:00:00Z' }
    api.getSchedule.mockResolvedValueOnce(once).mockResolvedValueOnce({
      ...once, status: 'completed', last_execution: { status: 'success', session_id: 'first-chat' },
    }).mockResolvedValueOnce({
      ...once, status: 'completed', last_execution: { status: 'failed', session_id: 'private' },
    })
    await expect(broker.request(open(true))).rejects.toMatchObject({ code: 'chat_unavailable' })
    await expect(broker.request(open())).resolves.toEqual({ opened: true })
    await expect(broker.request(open())).rejects.toMatchObject({ code: 'chat_ended' })
    expect(openSessionChat).toHaveBeenCalledWith('first-chat')
    expect(confirm).not.toHaveBeenCalled()
    expect(api.triggerSchedule).not.toHaveBeenCalled()
  })

  it('does not launch paused schedules, cancelled requests, or retry after an ambiguous response', async () => {
    const { api, broker, confirm, openSessionChat } = setup(registration)
    api.getSchedule.mockResolvedValueOnce({ ...schedule, status: 'paused' }).mockResolvedValue(schedule)
    await expect(broker.request(open(true))).rejects.toMatchObject({ code: 'chat_unavailable' })
    confirm.mockReturnValueOnce(false)
    await expect(broker.request(open(true))).rejects.toMatchObject({ code: 'cancelled' })
    api.triggerSchedule.mockRejectedValue(new Error('private-session-id'))
    await expect(broker.request(open(true))).rejects.toMatchObject({ code: 'request_failed', message: 'could not open the schedule chat' })
    await expect(broker.request(open())).rejects.toMatchObject({ code: 'chat_unavailable' })
    expect(api.triggerSchedule).toHaveBeenCalledOnce()
    expect(openSessionChat).not.toHaveBeenCalled()
  })

  it('requires explicit grants and rejects team registrations and arbitrary targets before lookup', async () => {
    for (const capability of registration.capabilities) {
      const { api, broker } = setup({ ...registration, capabilities: registration.capabilities.filter(c => c !== capability) })
      await expect(broker.request(open(true))).rejects.toMatchObject({ code: 'capability_denied' })
      expect(api.getSchedule).not.toHaveBeenCalled()
    }
    const team = setup({ ...registration, scope: 'team', team_id: 'team' })
    await expect(team.broker.request(open())).rejects.toMatchObject({ code: 'scope_boundary' })
    const { api, broker } = setup(registration)
    for (const payload of [{ id: '../s1' }, { id: 's1', url: '/foo' }, { id: 's1', session_id: 's2' }, { id: 's1', start: 1 }]) {
      await expect(broker.request(message('schedules.openchat', payload))).rejects.toMatchObject({ code: 'invalid_payload' })
    }
    expect(api.getSchedule).not.toHaveBeenCalled()
  })

  it('checks registration, tag policy, owner, scope, resource ID and reuse settings', async () => {
    const { api, broker, openSessionChat } = setup(registration)
    for (const overrides of [
      { labels: { ...schedule.labels, 'ccplant.io/addon': 'other' } }, { labels: { ...schedule.labels, purpose: 'other' } },
      { user_id: 'someone' }, { scope: 'team' }, { team_id: 'team' }, { id: 's2' }, { session_config: {} },
    ]) {
      api.getSchedule.mockResolvedValue({ ...schedule, ...overrides })
      await expect(broker.request(open(true))).rejects.toMatchObject({ code: 'resource_boundary' })
    }
    expect(api.triggerSchedule).not.toHaveBeenCalled()
    expect(openSessionChat).not.toHaveBeenCalled()
  })

  it('never replaces a shared or inaccessible session, and offers manual recovery after deletion', async () => {
    const { api, broker, openSessionChat } = setup(registration)
    api.getSchedule.mockResolvedValue({ ...schedule, last_execution: { status: 'success', session_id: 'previous' } })
    api.getSessionAccess.mockResolvedValueOnce({ mode: 'read_write' }).mockRejectedValueOnce({ status: 403 })
      .mockRejectedValueOnce({ status: 404 }).mockRejectedValueOnce({ status: 404 })
    await expect(broker.request(open(true))).rejects.toMatchObject({ code: 'access_denied' })
    await expect(broker.request(open(true))).rejects.toMatchObject({ code: 'request_failed' })
    await expect(broker.request(open())).rejects.toMatchObject({ code: 'chat_unavailable' })
    expect(openSessionChat).not.toHaveBeenCalled()
    expect(api.triggerSchedule).not.toHaveBeenCalled()
    await expect(broker.request(open(true))).resolves.toEqual({ opened: true })
    expect(openSessionChat).toHaveBeenCalledWith('new-chat')
  })
})

describe('AddonCapabilityBroker', () => {
  it('rejects malformed and oversized cross-origin messages', () => {
    expect(isAddonRequestMessage({ version: 1, addon: '../other', request_id: 'id', action: 'schedules.list' })).toBe(false)
    expect(isAddonRequestMessage({ version: 1, addon: 'review', request_id: 'id', action: 'schedules/list' })).toBe(false)
    expect(isAddonRequestMessage({ version: 1, addon: 'review', request_id: 'id', action: 'schedules.list', payload: { text: 'x'.repeat(128 * 1024) } })).toBe(false)
  })
  it('issues instance IDs and overwrites reserved labels', async () => {
    const { api, broker } = setup()
    api.createSchedule.mockImplementation(async (input) => ({ ...input, id: 'schedule-1', status: 'active', created_at: '', updated_at: '' }))
    const instance = await broker.request(message('instance.start')) as { instance_id: string }
    await broker.request(message('schedules.create', {
      instance_id: instance.instance_id,
      component: 'daily-review',
      resource: {
        name: 'Daily review', cron_expr: '0 9 * * *',
        labels: { 'ccplant.io/addon': 'attacker', custom: 'value' },
      },
    }))
    expect(api.createSchedule).toHaveBeenCalledWith(expect.objectContaining({
      labels: expect.objectContaining({
        'ccplant.io/addon': 'review',
        'ccplant.io/addon-instance': instance.instance_id,
        'ccplant.io/addon-component': 'daily-review',
        custom: 'value',
      }),
    }))
  })

  it('rejects ungranted capabilities and arbitrary instance IDs', async () => {
    const { broker } = setup()
    await expect(broker.request(message('workspaces.list', {}))).rejects.toMatchObject({ code: 'capability_denied' })
    await expect(broker.request(message('schedules.create', {
      instance_id: 'chosen-by-addon', component: 'task', resource: { name: 'Task', cron_expr: '* * * * *' },
    }))).rejects.toMatchObject({ code: 'invalid_instance' })
  })

  it('does not delete resources owned by another addon', async () => {
    const { api, broker } = setup()
    api.getSchedule.mockResolvedValue({ id: 'schedule-1', name: 'Other', labels: { 'ccplant.io/addon': 'other' } })
    await expect(broker.request(message('schedules.delete', { id: 'schedule-1' }))).rejects.toMatchObject({ code: 'resource_boundary' })
    expect(api.deleteSchedule).not.toHaveBeenCalled()
  })

  it('enforces required tags and discloses only granted tag keys', async () => {
    const restrictedAddon: AddonCatalogEntry = {
      ...addon,
      capabilities: [...addon.capabilities, 'workspaces.read'],
      tag_policy: { required: { environment: 'staging' }, visible_keys: ['environment', 'repository'] },
    }
    const { api, broker } = setup(restrictedAddon)
    api.createSchedule.mockImplementation(async (input) => ({ ...input, id: 'schedule-1', status: 'active', created_at: '', updated_at: '' }))
    const instance = await broker.request(message('instance.start')) as { instance_id: string }
    const created = await broker.request(message('schedules.create', {
      instance_id: instance.instance_id,
      component: 'review',
      resource: { name: 'Review', cron_expr: '0 9 * * *', labels: { environment: 'production', repository: 'acme/service' } },
    })) as { labels: Record<string, string> }
    expect(api.createSchedule).toHaveBeenCalledWith(expect.objectContaining({ labels: expect.objectContaining({ environment: 'staging', repository: 'acme/service' }) }))
    expect(created.labels).toMatchObject({ environment: 'staging', repository: 'acme/service', 'ccplant.io/addon': 'review' })

    await expect(broker.request(message('schedules.create', {
      instance_id: instance.instance_id,
      component: 'hidden',
      resource: { name: 'Hidden', cron_expr: '0 9 * * *', labels: { confidential: 'do-not-disclose' } },
    }))).rejects.toMatchObject({ code: 'tag_denied' })

    api.getSchedules.mockResolvedValue({ schedules: [
      { id: 'visible', name: 'Visible', status: 'active', created_at: '', updated_at: '', labels: { 'ccplant.io/addon': 'review', environment: 'staging', repository: 'acme/service', confidential: 'hidden' } },
      { id: 'outside', name: 'Outside', status: 'active', created_at: '', updated_at: '', labels: { 'ccplant.io/addon': 'review', environment: 'production' } },
    ] })
    const listed = await broker.request(message('schedules.list', {})) as { schedules: Array<{ id: string; labels: Record<string, string> }> }
    expect(api.getSchedules).toHaveBeenCalledWith(expect.objectContaining({ labels: { 'ccplant.io/addon': 'review', environment: 'staging' } }))
    expect(listed.schedules).toEqual([expect.objectContaining({ id: 'visible', labels: {
      'ccplant.io/addon': 'review', environment: 'staging', repository: 'acme/service',
    } })])

    api.listWorkspaces.mockResolvedValue({ workspaces: [
      { id: 'workspace-visible', name: 'Visible', scope: 'team', status: 'ready', created_at: '', tags: { environment: 'staging', repository: 'acme/service', confidential: 'hidden' } },
      { id: 'workspace-outside', name: 'Outside', scope: 'team', status: 'ready', created_at: '', tags: { environment: 'production' } },
    ] })
    const workspaces = await broker.request(message('workspaces.list', {})) as { workspaces: Array<{ id: string; tags: Record<string, string> }> }
    expect(workspaces.workspaces).toEqual([expect.objectContaining({ id: 'workspace-visible', tags: { environment: 'staging', repository: 'acme/service' } })])
  })

	it('pins team addons to their registered team for create, list, and delete', async () => {
		const teamAddon: AddonCatalogEntry = {
			...addon,
			name: 'ta-0123456789abcdef0123456789abcdef',
			scope: 'team',
			team_id: 'acme/platform',
			capabilities: [...addon.capabilities, 'workspaces.read'],
		}
		const { api, broker } = setup(teamAddon)
		const request = (action: string, payload?: unknown): AddonRequestMessage => ({
			version: 1, addon: teamAddon.name, request_id: crypto.randomUUID(), action, payload,
		})
		api.createSchedule.mockImplementation(async (input) => ({ ...input, id: 'schedule-1', status: 'active', created_at: '', updated_at: '' }))
		const instance = await broker.request(request('instance.start')) as { instance_id: string }
		await broker.request(request('schedules.create', {
			instance_id: instance.instance_id, component: 'review', resource: { name: 'Review', cron_expr: '0 9 * * *' },
		}))
		expect(api.createSchedule).toHaveBeenCalledWith(expect.objectContaining({ scope: 'team', team_id: 'acme/platform' }))

		await expect(broker.request(request('schedules.create', {
			instance_id: instance.instance_id, component: 'escape', resource: { name: 'Escape', cron_expr: '0 9 * * *', scope: 'user' },
		}))).rejects.toMatchObject({ code: 'scope_boundary' })

		api.getSchedules.mockResolvedValue({ schedules: [
			{ id: 'right', name: 'Right', status: 'active', created_at: '', updated_at: '', scope: 'team', team_id: 'acme/platform', labels: { 'ccplant.io/addon': teamAddon.name } },
			{ id: 'wrong', name: 'Wrong', status: 'active', created_at: '', updated_at: '', scope: 'team', team_id: 'acme/other', labels: { 'ccplant.io/addon': teamAddon.name } },
		] })
		const listed = await broker.request(request('schedules.list', {})) as { schedules: Array<{ id: string }> }
		expect(listed.schedules.map((item) => item.id)).toEqual(['right'])
		expect(api.getSchedules).toHaveBeenCalledWith(expect.objectContaining({ scope: 'team', team_id: 'acme/platform' }))

		api.getSchedule.mockResolvedValue({ id: 'wrong', name: 'Wrong', scope: 'team', team_id: 'acme/other', labels: { 'ccplant.io/addon': teamAddon.name } })
		await expect(broker.request(request('schedules.delete', { id: 'wrong' }))).rejects.toMatchObject({ code: 'resource_boundary' })
		expect(api.deleteSchedule).not.toHaveBeenCalled()
	})

  it('rejects secrets in addon messages', async () => {
    const { broker } = setup()
    const instance = await broker.request(message('instance.start')) as { instance_id: string }
    await expect(broker.request(message('webhooks.create', {
      instance_id: instance.instance_id,
      component: 'pull-request',
      resource: { name: 'PR', type: 'github', secret: 'stolen', triggers: [{ name: 'PR', conditions: { github: { events: ['pull_request'] } } }] },
    }))).rejects.toBeInstanceOf(AddonBrokerError)
  })

  it('returns only selection-safe session profile fields and pins team scope', async () => {
    const teamAddon: AddonCatalogEntry = {
      ...addon,
      name: 'ta-0123456789abcdef0123456789abcdef',
      scope: 'team',
      team_id: 'acme/platform',
      capabilities: [...addon.capabilities, 'session-profiles.read'],
    }
    const { api, broker } = setup(teamAddon)
    api.getSessionProfiles.mockResolvedValue({ session_profiles: [
      { id: 'safe', name: 'Review', description: 'PR review', scope: 'team', team_id: 'acme/platform', is_default: true, config: { environment: { TOKEN: 'secret' }, secret_ids: ['secret-id'] }, created_at: '', updated_at: '' },
      { id: 'other', name: 'Other', scope: 'team', team_id: 'acme/other', created_at: '', updated_at: '' },
    ] })
    const request = (action: string, payload?: unknown): AddonRequestMessage => ({
      version: 1, addon: teamAddon.name, request_id: crypto.randomUUID(), action, payload,
    })

    const listed = await broker.request(request('profiles.list', {})) as { session_profiles: unknown[] }
    expect(api.getSessionProfiles).toHaveBeenCalledWith({ scope: 'team', team_id: 'acme/platform' })
    expect(listed.session_profiles).toEqual([{
      id: 'safe', name: 'Review', description: 'PR review', scope: 'team', team_id: 'acme/platform', is_default: true,
    }])
    expect(JSON.stringify(listed)).not.toContain('secret')
  })

  it('rate limits a compromised addon', async () => {
    const { broker } = setup()
    for (let index = 0; index < 60; index += 1) await broker.request(message('schedules.list', {}))
    await expect(broker.request(message('schedules.list', {}))).rejects.toMatchObject({ code: 'rate_limited' })
  })
})
