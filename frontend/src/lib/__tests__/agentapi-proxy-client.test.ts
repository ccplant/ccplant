import { afterEach, describe, expect, it, vi } from 'vitest';

import { AgentAPIProxyClient, AgentAPIProxyError } from '../agentapi-proxy-client';

describe('AgentAPIProxyClient herdr-core transport', () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('subscribes to terminal changes through the session-scoped event stream', () => {
    class FakeEventSource {
      static instance: FakeEventSource;
      static readonly OPEN = 1;
      readyState = FakeEventSource.OPEN;
      onopen: (() => void) | null = null;
      onmessage: ((event: MessageEvent) => void) | null = null;
      onerror: ((event: Event) => void) | null = null;
      addEventListener = vi.fn();
      close = vi.fn();
      constructor(readonly url: string) { FakeEventSource.instance = this; }
    }
    vi.stubGlobal('EventSource', FakeEventSource);
    const onEvent = vi.fn();
    const client = new AgentAPIProxyClient({ baseURL: '/api/v1' });

    const subscription = client.subscribeToHerdrEvents('session-a', onEvent);
    expect(FakeEventSource.instance.url).toBe('/api/v1/session-a/herdr/events');
    FakeEventSource.instance.onmessage?.(new MessageEvent('message', { data: '{"seq":1}' }));
    expect(onEvent).toHaveBeenCalledOnce();

    subscription.close();
    expect(FakeEventSource.instance.close).toHaveBeenCalledOnce();
  });

  it('lists terminals through the session-scoped JSON-RPC bridge', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({
        jsonrpc: '2.0', id: 1,
        result: { terminals: [{ address: 't7', name: 'review', state: 'live', status: { state: 'working' } }] },
      }), { status: 200, headers: { 'Content-Type': 'application/json' } }),
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await expect(client.listHerdrTerminals('session-a')).resolves.toEqual([
      { address: 't7', name: 'review', state: 'live', status: { state: 'working' } },
    ]);
    expect(fetchMock).toHaveBeenCalledWith(
      'http://proxy.example.test/session-a/herdr/rpc',
      expect.objectContaining({ method: 'POST' }),
    );
    const request = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(JSON.parse(request.body as string)).toMatchObject({ method: 'terminal.list', params: { all: false } });
  });

  it('sends prompts with terminal.send', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { turn: 3 } }), {
        status: 200, headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await client.sendHerdrTerminal('session-a', 't7', 'continue');
    const request = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(JSON.parse(request.body as string)).toMatchObject({
      method: 'terminal.send', params: { terminal: 't7', text: 'continue', wait: false },
    });
  });
});

describe('AgentAPIProxyClient session deletion', () => {
  afterEach(() => { vi.restoreAllMocks(); });

  it('only requests forced cleanup when explicitly selected', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => new Response(null, { status: 204 }));
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });
    await client.delete('session-id');
    await client.delete('session-id', { force: true });
    expect(fetchMock).toHaveBeenNthCalledWith(1, 'http://proxy.example.test/sessions/session-id', expect.objectContaining({ method: 'DELETE' }));
    expect(fetchMock).toHaveBeenNthCalledWith(2, 'http://proxy.example.test/sessions/session-id?finalize_failed=true', expect.objectContaining({ method: 'DELETE' }));
  });
});

describe('AgentAPIProxyClient team settings', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it.each([
    ['get', (client: AgentAPIProxyClient) => client.getSettings('acme/platform')],
    ['save', (client: AgentAPIProxyClient) => client.saveSettings('acme/platform', {})],
    ['delete', (client: AgentAPIProxyClient) => client.deleteSettings('acme/platform')],
  ])('preserves the organization/team identifier when settings are %s', async (_operation, request) => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({}), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await request(client);

    expect(fetchMock).toHaveBeenCalledWith(
      'http://proxy.example.test/settings/acme%2Fplatform',
      expect.any(Object),
    );
  });

  it('binds member changes to the selected team, principal and generation', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => new Response(null, { status: 204 }));
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });
    await client.changeTeamMember('team/a', 'member/b', 1, 'grant');
    await client.changeTeamMember('team/a', 'member/b', 2, 'admin');
    await client.changeTeamMember('team/a', 'member/b', 3, 'revoke');
    const base = 'http://proxy.example.test/teams/team%2Fa/members';
    expect(fetchMock).toHaveBeenCalledWith(base, expect.objectContaining({ method: 'POST', body: JSON.stringify({ principal_id: 'member/b', expected_generation: 1, role: 'member' }) }));
    expect(fetchMock).toHaveBeenCalledWith(base + '/member%2Fb', expect.objectContaining({ method: 'PATCH', body: JSON.stringify({ principal_id: 'member/b', expected_generation: 2, role: 'admin' }) }));
    expect(fetchMock).toHaveBeenCalledWith(base + '/member%2Fb?expected_generation=3', expect.objectContaining({ method: 'DELETE' }));
  });

  it('synchronizes members through the encoded team endpoint', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ operation_id: 'op-1', member_count: 2 }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await expect(client.syncTeamMembers('acme/platform')).resolves.toMatchObject({ operation_id: 'op-1', member_count: 2 });
    expect(fetchMock).toHaveBeenCalledWith(
      'http://proxy.example.test/teams/acme%2Fplatform/members/sync',
      expect.objectContaining({ method: 'POST' }),
    );
  });
});

describe('AgentAPIProxyClient Session Runner Pools', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('lists the healthy pools available to the current user', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({
        session_pools: [{ name: 'native-linux', enabled: true, labels: { arch: 'amd64' } }],
      }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await expect(client.getAvailableSessionPools()).resolves.toEqual([
      { name: 'native-linux', enabled: true, labels: { arch: 'amd64' } },
    ]);
    expect(fetchMock).toHaveBeenCalledWith(
      'http://proxy.example.test/available-session-pools',
      expect.any(Object),
    );
  });

  it('lists pools available to the selected team', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({
        session_pools: [{ name: 'team-linux', enabled: true }],
      }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await expect(client.getAvailableSessionPools('acme/platform')).resolves.toEqual([
      { name: 'team-linux', enabled: true },
    ]);
    expect(fetchMock).toHaveBeenCalledWith(
      'http://proxy.example.test/available-session-pools?team_id=acme%2Fplatform',
      expect.any(Object),
    );
  });

  it('creates team-owned managers and pools with the selected team ID', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(new Response(JSON.stringify({
        manager: { id: 'manager-a', name: 'Team Manager', scope: 'team', owner_id: 'acme/platform', enabled: false },
        registration_token: 'one-time-token', expires_at: '2026-12-10T12:00:00Z',
      }), { status: 201, headers: { 'Content-Type': 'application/json' } }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ name: 'team-pool', enabled: true }), {
        status: 201, headers: { 'Content-Type': 'application/json' },
      }));
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await client.createClusterSessionManager('Team Manager', 'team', 'acme/platform');
    await client.createSessionPool({ name: 'team-pool', team_id: 'acme/platform' });

    expect(JSON.parse(String((fetchMock.mock.calls[0][1] as RequestInit).body))).toEqual({
      name: 'Team Manager', scope: 'team', team_id: 'acme/platform',
    });
    expect(JSON.parse(String((fetchMock.mock.calls[1][1] as RequestInit).body))).toEqual({
      name: 'team-pool', team_id: 'acme/platform',
    });
  });
});

describe('AgentAPIProxyClient concurrent reads', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('shares an identical in-flight GET across client instances', async () => {
    let resolveFetch!: (response: Response) => void;
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(() =>
      new Promise<Response>(resolve => { resolveFetch = resolve; })
    );
    const firstClient = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });
    const secondClient = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    const first = firstClient.search({ limit: 1000, scope: 'user' });
    const second = secondClient.search({ limit: 1000, scope: 'user' });

    expect(fetchMock).toHaveBeenCalledTimes(1);
    resolveFetch(new Response(JSON.stringify({ sessions: [] }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    }));
    await expect(Promise.all([first, second])).resolves.toEqual([
      { sessions: [] },
      { sessions: [] },
    ]);
  });
});

describe('AgentAPIProxyClient session scope isolation', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('keeps only sessions from the requested team', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({
        sessions: [
          { session_id: 'team-a', scope: 'team', team_id: 'acme/a' },
          { session_id: 'team-b', scope: 'team', team_id: 'acme/b' },
          { session_id: 'personal', scope: 'user' },
        ],
      }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await expect(client.search({ scope: 'team', team_id: 'acme/a' })).resolves.toEqual({
      sessions: [{ session_id: 'team-a', scope: 'team', team_id: 'acme/a' }],
    });
  });

  it('treats legacy sessions without a scope as personal', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({
        sessions: [
          { session_id: 'legacy-personal' },
          { session_id: 'team', scope: 'team', team_id: 'acme/a' },
        ],
      }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await expect(client.search({ scope: 'user' })).resolves.toEqual({
      sessions: [{ session_id: 'legacy-personal' }],
    });
  });
});

describe('AgentAPIProxyClient ACP message history', () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllEnvs();
  });

  it('resumes a session only through the explicit resume endpoint', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ session_id: 'session-1', status: 'restoring' }), {
        status: 202,
        headers: { 'Content-Type': 'application/json' },
      })
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await expect(client.resumeSession('session-1')).resolves.toEqual({
      session_id: 'session-1',
      status: 'restoring',
    });
    expect(fetchMock).toHaveBeenCalledWith(
      'http://proxy.example.test/sessions/session-1/resume',
      expect.objectContaining({ method: 'POST' }),
    );
  });

  it('suspends a session through the explicit suspend endpoint', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ session_id: 'session-1', status: 'suspending' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await expect(client.suspendSession('session-1')).resolves.toEqual({
      session_id: 'session-1',
      status: 'suspending',
    });
    expect(fetchMock).toHaveBeenCalledWith(
      'http://proxy.example.test/sessions/session-1/suspend',
      expect.objectContaining({ method: 'POST' }),
    );
  });

  it('rejects when history cannot be fetched instead of returning an empty history', async () => {
    vi.spyOn(globalThis, 'fetch').mockRejectedValueOnce(new Error('connection lost'));
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await expect(client.getACPMessageHistory('session-1', 'acp-session-1')).rejects.toMatchObject({
      status: 0,
      code: 'NETWORK_ERROR',
      message: 'connection lost',
    } satisfies Partial<AgentAPIProxyError>);
  });

  it('sends text and image content blocks unchanged to an ACP session', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ ok: true }), {
        status: 202,
        headers: { 'Content-Type': 'application/json' },
      })
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    await client.sendACPPrompt(
      'session-1',
      'acp-session-1',
      [
        { type: 'text', text: 'What is in this image?' },
        { type: 'image', mimeType: 'image/png', data: 'iVBORw0KGgo=' },
      ],
      42
    );

    const request = fetchMock.mock.calls[0][1] as RequestInit;
    expect(JSON.parse(String(request.body))).toMatchObject({
      id: 42,
      method: 'session/prompt',
      params: {
        sessionId: 'acp-session-1',
        prompt: [
          { type: 'text', text: 'What is in this image?' },
          { type: 'image', mimeType: 'image/png', data: 'iVBORw0KGgo=' },
        ],
      },
    });
  });

  it('restores ACP image output from message history', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({
        messages: [{
          jsonrpc: '2.0',
          method: 'session/update',
          params: {
            sessionId: 'acp-session-1',
            time: '2026-07-25T00:00:00Z',
            update: {
              sessionUpdate: 'agent_message_chunk',
              content: { type: 'image', mimeType: 'image/png', data: 'iVBORw0KGgo=' },
            },
          },
        }],
        userPromptCount: 0,
        lastEventId: 7,
        userPrompts: [],
      }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    const history = await client.getACPMessageHistory('session-1', 'acp-session-1');

    expect(history.messages).toHaveLength(1);
    expect(history.messages[0].images).toEqual([
      { mimeType: 'image/png', data: 'iVBORw0KGgo=' },
    ]);
    expect(history.lastEventId).toBe(7);
  });

  it('restores images nested in completed ACP tool results', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({
        messages: [
          {
            jsonrpc: '2.0',
            method: 'session/update',
            params: {
              sessionId: 'acp-session-1',
              update: {
                sessionUpdate: 'tool_call',
                toolCallId: 'image-tool-1',
                kind: 'other',
                title: 'Generate image',
              },
            },
          },
          {
            jsonrpc: '2.0',
            method: 'session/update',
            params: {
              sessionId: 'acp-session-1',
              update: {
                sessionUpdate: 'tool_call_update',
                toolCallId: 'image-tool-1',
                status: 'completed',
                content: [{
                  type: 'content',
                  content: {
                    type: 'image',
                    mimeType: 'image/png',
                    data: 'generated-image-data',
                    uri: '/tmp/generated.png',
                  },
                }],
              },
            },
          },
        ],
        userPromptCount: 0,
        userPrompts: [],
      }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });

    const history = await client.getACPMessageHistory('session-1', 'acp-session-1');
    const toolResult = history.messages.find(message => message.role === 'tool_result');

    expect(toolResult?.images).toEqual([
      { mimeType: 'image/png', data: 'generated-image-data' },
    ]);
  });

  it('does not ask the BFF to inject the login token into a session body', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ session_id: 'session-1' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({
      baseURL: 'http://proxy.example.test',
      apiKey: 'login-api-key',
    });

    await client.start({ params: { message: 'hello' } });

    const request = fetchMock.mock.calls[0][1] as RequestInit;
    expect(new Headers(request.headers).get('x-inject-github-token')).toBeNull();
    expect(String(request.body)).not.toContain('login-api-key');
  });

  it('registers a one-time session secret without logging its value', async () => {
    vi.stubEnv('NODE_ENV', 'development');
    const logSpy = vi.spyOn(console, 'log').mockImplementation(() => undefined);
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({
        secret_id: 'secret-1',
        expires_at: '2026-09-24T05:00:00Z',
        local_url: 'http+unix://%2Ftmp%2Fccplant%2Fprovisioner.sock/one-time-secrets/secret-1',
      }), {
        status: 201,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({
      baseURL: 'http://proxy.example.test',
      apiKey: 'login-api-key',
      debug: true,
    });

    await client.createSessionSecret('session/one', 'one-time-value', 1800);

    expect(fetchMock).toHaveBeenCalledWith(
      'http://proxy.example.test/sessions/session%2Fone/secrets',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ value: 'one-time-value', expires_in_seconds: 1800 }),
      }),
    );
    expect(JSON.stringify(logSpy.mock.calls)).not.toContain('one-time-value');
  });

  it('reauthorizes a consumed session secret without resending its value', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({
        secret_id: 'secret/one',
        expires_at: '2026-09-25T05:00:00Z',
        local_url: 'http+unix://%2Ftmp%2Fccplant%2Fprovisioner.sock/one-time-secrets/secret%2Fone',
      }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({
      baseURL: 'http://proxy.example.test',
      apiKey: 'login-api-key',
    });

    await client.reauthorizeSessionSecret('session/one', 'secret/one', 1800);

    expect(fetchMock).toHaveBeenCalledWith(
      'http://proxy.example.test/sessions/session%2Fone/secrets/secret%2Fone/reauthorize',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ expires_in_seconds: 1800 }),
      }),
    );
    expect(JSON.stringify(fetchMock.mock.calls)).not.toContain('one-time-value');
  });

  it('lists session secret metadata without secret values', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({
        secrets: [{
          secret_id: 'secret-1',
          status: 'consumed',
          created_at: '2026-09-25T05:00:00Z',
          expires_at: '2026-09-25T05:10:00Z',
          consumed_at: '2026-09-25T05:01:00Z',
        }],
      }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({
      baseURL: 'http://proxy.example.test',
      apiKey: 'login-api-key',
    });

    const response = await client.listSessionSecrets('session/one');

    expect(fetchMock).toHaveBeenCalledWith(
      'http://proxy.example.test/sessions/session%2Fone/secrets',
      expect.any(Object),
    );
    expect(response.secrets[0]).toMatchObject({ secret_id: 'secret-1', status: 'consumed' });
    expect(JSON.stringify(response)).not.toContain('one-time-value');
  });

  it('never enables debug logging in production even when requested', async () => {
    vi.stubEnv('NODE_ENV', 'production');
    const logSpy = vi.spyOn(console, 'log').mockImplementation(() => undefined);
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ name: 'alice', has_data: true }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({
      baseURL: 'http://proxy.example.test',
      apiKey: 'login-api-key',
      debug: true,
    });

    await client.uploadCredentials('alice', { token: 'credential-secret' });

    expect(logSpy).not.toHaveBeenCalled();
  });

  it('omits request and response secrets from opt-in development logs', async () => {
    vi.stubEnv('NODE_ENV', 'development');
    const logSpy = vi.spyOn(console, 'log').mockImplementation(() => undefined);
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ id: 'slackbot-1' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    const client = new AgentAPIProxyClient({
      baseURL: 'http://proxy.example.test?token=url-secret',
      apiKey: 'login-api-key',
      debug: true,
    });

    await client.createSlackBot({
      name: 'bot',
      bot_token: 'xoxb-super-secret',
      app_token: 'xapp-super-secret',
    });

    const serializedLogs = JSON.stringify(logSpy.mock.calls);
    expect(serializedLogs).not.toContain('xoxb-super-secret');
    expect(serializedLogs).not.toContain('xapp-super-secret');
    expect(serializedLogs).not.toContain('login-api-key');
    expect(serializedLogs).not.toContain('url-secret');
  });
});

describe('AgentAPIProxyClient ACP SSE cursor', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('resumes after the history cursor and ignores replayed event IDs', () => {
    class FakeEventSource {
      static readonly CONNECTING = 0;
      static readonly OPEN = 1;
      static readonly CLOSED = 2;
      static instances: FakeEventSource[] = [];
      readonly url: string;
      readyState = FakeEventSource.OPEN;
      onopen: (() => void) | null = null;
      onmessage: ((event: MessageEvent) => void) | null = null;
      onerror: ((event: Event) => void) | null = null;

      constructor(url: string | URL) {
        this.url = String(url);
        FakeEventSource.instances.push(this);
      }

      close() {}
      addEventListener() {}
    }
    vi.stubGlobal('EventSource', FakeEventSource);

    const onMessage = vi.fn();
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });
    const subscription = client.subscribeToACPSessionEvents('session-1', 'acp-1', {
      onMessage,
      onChunk: vi.fn(),
      onThoughtChunk: vi.fn(),
      onPermission: vi.fn(),
      onError: vi.fn(),
    }, 7);

    const source = FakeEventSource.instances[0];
    expect(source.url).toBe('http://proxy.example.test/session-1/sse?view=browser&lastEventId=7');
    const payload = JSON.stringify({
      jsonrpc: '2.0',
      method: 'session/update',
      params: { update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'hello' } } },
    });
    source.onmessage?.(new MessageEvent('message', { data: payload, lastEventId: '7' }));
    source.onmessage?.(new MessageEvent('message', { data: payload, lastEventId: '8' }));

    expect(onMessage).toHaveBeenCalledTimes(1);
    subscription.close();
  });

  it('stops reconnecting after a permanent upstream SSE error', async () => {
    vi.useFakeTimers();
    class FakeEventSource {
      static readonly CONNECTING = 0;
      static readonly OPEN = 1;
      static readonly CLOSED = 2;
      static instances: FakeEventSource[] = [];
      readyState = FakeEventSource.OPEN;
      onopen: (() => void) | null = null;
      onmessage: ((event: MessageEvent) => void) | null = null;
      onerror: ((event: Event) => void) | null = null;
      private listeners = new Map<string, (event: MessageEvent) => void>();
      constructor(readonly url: string) { FakeEventSource.instances.push(this); }
      close() {}
      addEventListener(type: string, listener: EventListenerOrEventListenerObject) {
        this.listeners.set(type, listener as (event: MessageEvent) => void);
      }
      emit(type: string, data: string) {
        this.listeners.get(type)?.(new MessageEvent(type, { data }));
      }
    }
    vi.stubGlobal('EventSource', FakeEventSource);

    const client = new AgentAPIProxyClient({ baseURL: '/api/v1' });
    const subscription = client.subscribeToACPSessionEvents('missing', 'acp-1', {
      onMessage: vi.fn(),
      onChunk: vi.fn(),
      onThoughtChunk: vi.fn(),
      onPermission: vi.fn(),
      onError: vi.fn(),
    });
    FakeEventSource.instances[0].onopen?.();
    FakeEventSource.instances[0].emit(
      'agentapi_upstream_error',
      JSON.stringify({ status: 404, retryable: false }),
    );
    await vi.runAllTimersAsync();

    expect(FakeEventSource.instances).toHaveLength(1);
    subscription.close();
    vi.useRealTimers();
  });

  it('uses the bridge status stream instead of inferring status from ACP messages', () => {
    class FakeEventSource {
      static readonly CONNECTING = 0;
      static readonly OPEN = 1;
      static readonly CLOSED = 2;
      static instance: FakeEventSource;
      readonly url: string;
      readyState = FakeEventSource.OPEN;
      onopen: (() => void) | null = null;
      onmessage: ((event: MessageEvent) => void) | null = null;
      onerror: ((event: Event) => void) | null = null;

      private listeners = new Map<string, (event: MessageEvent) => void>();

      constructor(url: string | URL) {
        this.url = String(url);
        FakeEventSource.instance = this;
      }

      addEventListener(type: string, listener: EventListenerOrEventListenerObject) {
        this.listeners.set(type, listener as (event: MessageEvent) => void);
      }

      emit(type: string, data: string) { this.listeners.get(type)?.(new MessageEvent(type, { data })); }

      close() {}
    }
    vi.stubGlobal('EventSource', FakeEventSource);

    const onStatus = vi.fn();
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });
    const subscription = client.subscribeToACPStatus('session-1', onStatus);
    const source = FakeEventSource.instance;

    expect(source.url).toBe('http://proxy.example.test/session-1/events');
    source.emit('status_change', JSON.stringify({ status: 'running' }));
    source.emit('status_change', JSON.stringify({ status: 'stable' }));

    expect(onStatus.mock.calls).toEqual([
      [{ status: 'running' }],
      [{ status: 'stable' }],
    ]);
    subscription.close();
  });
});

describe('AgentAPIProxyClient ACP initialization subscription', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('uses the successful handshake as the real subscription and buffers events until history loads', async () => {
    const close = vi.fn();
    class FakeEventSource {
      static readonly CONNECTING = 0;
      static readonly OPEN = 1;
      static readonly CLOSED = 2;
      static instance: FakeEventSource;
      readyState = FakeEventSource.OPEN;
      onopen: (() => void) | null = null;
      onmessage: ((event: MessageEvent) => void) | null = null;
      onerror: ((event: Event) => void) | null = null;
      constructor(readonly url: string) { FakeEventSource.instance = this; }
      close = close;
      addEventListener() {}
    }
    vi.stubGlobal('EventSource', FakeEventSource);

    const onMessage = vi.fn();
    const client = new AgentAPIProxyClient({ baseURL: '/api/v1' });
    const subscription = client.subscribeToACPSessionEventsForInitialization('session-1', {
      onMessage,
      onChunk: vi.fn(),
      onThoughtChunk: vi.fn(),
      onPermission: vi.fn(),
      onError: vi.fn(),
    });
    expect(FakeEventSource.instance.url).toBe('/api/v1/session-1/sse?view=browser');
    FakeEventSource.instance.onopen?.();

    await expect(subscription.opened).resolves.toBe(true);
    expect(close).not.toHaveBeenCalled();

    const payload = JSON.stringify({
      jsonrpc: '2.0',
      method: 'session/update',
      params: { update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'live' } } },
    });
    FakeEventSource.instance.onmessage?.(new MessageEvent('message', { data: payload, lastEventId: '7' }));
    FakeEventSource.instance.onmessage?.(new MessageEvent('message', { data: payload, lastEventId: '8' }));
    expect(onMessage).not.toHaveBeenCalled();

    subscription.resumeAfterHistory(7);
    expect(onMessage).toHaveBeenCalledOnce();
    subscription.close();
  });

  it('reports an unsuccessful initial handshake when the SSE endpoint errors', async () => {
    class FakeEventSource {
      static readonly CONNECTING = 0;
      static readonly OPEN = 1;
      static readonly CLOSED = 2;
      static instance: FakeEventSource;
      readyState = FakeEventSource.CONNECTING;
      onopen: (() => void) | null = null;
      onmessage: ((event: MessageEvent) => void) | null = null;
      onerror: ((event: Event) => void) | null = null;
      constructor(readonly url: string) { FakeEventSource.instance = this; }
      close() {}
      addEventListener() {}
    }
    vi.stubGlobal('EventSource', FakeEventSource);

    const client = new AgentAPIProxyClient({ baseURL: '/api/v1' });
    const subscription = client.subscribeToACPSessionEventsForInitialization('session-1', {
      onMessage: vi.fn(),
      onChunk: vi.fn(),
      onThoughtChunk: vi.fn(),
      onPermission: vi.fn(),
      onError: vi.fn(),
    });
    FakeEventSource.instance.onerror?.(new Event('error'));

    await expect(subscription.opened).resolves.toBe(false);
    subscription.close();
  });
});

describe('session settings reload', () => {
  afterEach(() => vi.restoreAllMocks());
  it('requests a complete reload with an idempotency key', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(new Response(
      JSON.stringify({ session_id: 'one', request_id: 'operation' }),
      { status: 202, headers: { 'Content-Type': 'application/json' } },
    ));
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });
    await client.restartSession('one');
    const [url, options] = fetchMock.mock.calls[0];
    expect(url).toBe('http://proxy.example.test/sessions/one/restart');
    expect(JSON.parse(options!.body as string)).toEqual({ reload_settings: true, busy_policy: 'wait' });
    expect(new Headers(options!.headers).get('Idempotency-Key')).toBeTruthy();
  });
  it('reads operation status without waking the session', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(new Response(
      JSON.stringify({ phase: 'paused', revision: 2 }), { status: 200 },
    ));
    const client = new AgentAPIProxyClient({ baseURL: 'http://proxy.example.test' });
    await expect(client.restartStatus('one')).resolves.toEqual({ phase: 'paused', revision: 2 });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock.mock.calls[0][0]).toBe('http://proxy.example.test/sessions/one/restart');
    expect(fetchMock.mock.calls[0][1]?.method ?? 'GET').toBe('GET');
  });
});
