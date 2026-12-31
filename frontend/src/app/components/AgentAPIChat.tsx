'use client';

import { visiblePlanMessages } from '../../lib/acp-plan';
import ACPAsyncTaskCard from './ACPAsyncTaskCard';
import { ACPSubagentTree } from './ACPSubagentTree';
import { displayTerminalsByTool } from '../../lib/acp-terminal';
import { sessionEventMessages } from '../../lib/acp-session-events';
import { useState, useEffect, useRef, useCallback, useMemo, type ClipboardEvent, type ReactElement, type TouchEvent } from 'react';
import { useSearchParams, useRouter } from 'next/navigation';
import SessionChatHeading from './SessionChatHeading';
import { createAgentAPIProxyClientFromStorage, ACPSessionInfo, ACPConfigOption, ACPUserPromptInfo, SessionSecretMetadata } from '../../lib/agentapi-proxy-client';
import { AgentAPIProxyError } from '../../lib/agentapi-proxy-client';
import { createACPServerClientFromStorage, ACPServerClient } from '../../lib/acp-server-client';
import ACPRewindControls from './ACPRewindControls';
import { Alert } from '@/design-system';
import { ACPElicitationCard } from './ACPElicitationCard';
import type { ACPElicitation, ACPElicitationResult } from '@/lib/acp-elicitation';
import { getACPServerEnabled } from '../../types/settings';
import { Session, SessionAnnotations, SessionMessage, SessionMessageListResponse, PendingAction } from '../../types/agentapi';
import { useBackgroundAwareInterval, usePageVisibility } from '../hooks/usePageVisibility';
import { messageTemplateManager } from '../../utils/messageTemplateManager';
import { MessageTemplate } from '../../types/messageTemplate';
import { recentMessagesManager } from '../../utils/recentMessagesManager';
import { pushNotificationManager } from '../../utils/pushNotification';
import { getEnterKeyBehavior, getFontSettings, FontSettings, setFontSettings as saveFontSettings, FontFamily } from '../../types/settings';
import ShareSessionButton from './ShareSessionButton';
import SandboxDomainsButton from './SandboxDomainsButton';
import MessageItem from './MessageItem';
import ToolExecutionPane from './ToolExecutionPane';
import HerdrTerminalPanel from './HerdrTerminalPanel';
import AgentQuestionCard from './AgentQuestionCard';
import type { ACPPermission } from '@/lib/acp-permission';
import SessionListSidebar from './SessionListSidebar';
import { canRebuildCompleteHistoryWindow, mergeRefreshedMessageHistory, replaceRebuiltMessageHistory } from './messageHistory';

const SIDEBAR_VISIBLE_KEY = 'session_list_sidebar_visible';

// Define local types for agent status
interface AgentStatus {
  status: 'stable' | 'running' | 'error';
  last_activity?: string;
  current_task?: string;
  /** Provisioner error message when status is 'error' */
  message?: string;
  error_code?: string;
}

type MessageSSEConnectionStatus = 'connecting' | 'connected';

// Normalize raw proxy statuses to the three values the UI knows.
// The proxy can return 'cancel', 'stopped', etc. after a cancel — treat them as stable.
function normalizeAgentStatus(raw: string): 'stable' | 'running' | 'error' {
  if (raw === 'running') return 'running';
  if (raw === 'error') return 'error';
  return 'stable';
}

function isACPAgentType(agentType?: string | null): boolean {
  return !!agentType && (agentType.includes('acp') || agentType === 'pi' || agentType === 'cursor');
}

// Type guard function to validate session message response
function isValidSessionMessageResponse(response: unknown): response is SessionMessageListResponse {
  return (
    response !== null &&
    typeof response === 'object' &&
    'messages' in response &&
    Array.isArray((response as SessionMessageListResponse).messages)
  );
}

type RelatedLink = {
  type: 'pr' | 'issue';
  url: string;
};

function getSessionFromList(sessions: Session[], sessionId: string): Session | undefined {
  return sessions.find(session => session.session_id === sessionId);
}

function getRelatedLinks(annotations?: SessionAnnotations): RelatedLink[] {
  return [
    annotations?.pr_url ? { type: 'pr' as const, url: annotations.pr_url } : null,
    annotations?.issue_url ? { type: 'issue' as const, url: annotations.issue_url } : null,
  ].filter((link): link is RelatedLink => Boolean(link));
}

function getGitHubLinkParts(url: string, type: RelatedLink['type']) {
  const urlParts = url.split('/');
  const marker = type === 'pr' ? 'pull' : 'issues';
  const markerIndex = urlParts.findIndex(part => part === marker);
  const domain = urlParts[2] || '';
  const number = markerIndex >= 0 ? urlParts[markerIndex + 1] || '' : '';
  const owner = markerIndex >= 2 ? urlParts[markerIndex - 2] || '' : '';
  const repo = markerIndex >= 1 ? urlParts[markerIndex - 1] || '' : '';
  const repoName = owner && repo ? `${owner}/${repo}` : '';
  return { domain, number, repoName, isGitHubCom: domain === 'github.com' };
}

function formatACPModelValue(value: unknown): string | null {
  if (typeof value === 'string') {
    const trimmed = value.trim();
    return trimmed.length > 0 ? trimmed : null;
  }

  if (typeof value === 'number' || typeof value === 'boolean') {
    return String(value);
  }

  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    return null;
  }

  const record = value as Record<string, unknown>;
  const provider = formatACPModelValue(record.provider);
  const direct =
    formatACPModelValue(record.id) ||
    formatACPModelValue(record.model) ||
    formatACPModelValue(record.modelId) ||
    formatACPModelValue(record.name) ||
    formatACPModelValue(record.displayName) ||
    formatACPModelValue(record.value) ||
    formatACPModelValue(record.currentValue) ||
    formatACPModelValue(record.default);

  if (provider && direct && !direct.includes(provider)) {
    return `${provider}/${direct}`;
  }
  return direct;
}

interface ACPModelOption {
  value: string;
  label: string;
  description?: string;
  reasoningEfforts?: string[];
  group?: string;
}

function getACPConfigOptionId(option: ACPConfigOption | undefined): string | null {
  if (!option) return null;
  return formatACPModelValue(option.id) || formatACPModelValue(option.key);
}

function getACPConfigOptionCurrentValue(option: ACPConfigOption | undefined): string | null {
  if (!option) return null;
  return (
    formatACPModelValue(option.currentValue) ||
    formatACPModelValue(option.value) ||
    formatACPModelValue(option.default)
  );
}

// ACP agents that do not advertise a model config option still accept the
// conventional "model" config id for session/set_config_option.
const ACP_MODEL_CONFIG_ID_FALLBACK = 'model';

// ACP agents validate the model value against the options they advertise, so
// profile-configured candidates that the agent never offered cannot be
// applied. Keep the dropdown grouping explicit about that.
const ACP_PROFILE_MODEL_GROUP = 'プロファイルのモデル候補（エージェント未対応の場合は拒否されます）';

function formatACPModelUpdateError(
  message: string,
  agentOptions: ACPModelOption[],
  rejectedValue?: string
): string {
  if (!message.includes('-32602')) return message;

  const target = rejectedValue ? `「${rejectedValue}」` : 'このモデル文字列';
  // Only the agent's own options are guaranteed to be accepted. Listing the
  // merged dropdown here used to advertise profile-only values as available.
  const available = agentOptions.map(option => option.value).filter(Boolean);
  const known = rejectedValue ? agentOptions.some(option => option.value === rejectedValue) : true;

  const base =
    available.length === 0
      ? `エージェントが${target}を受け付けませんでした（-32602 Invalid params）`
      : `エージェントが${target}を受け付けませんでした。エージェントが切り替え可能なモデル: ${available.join(', ')}`;

  if (known) return base;
  return `${base}。セッションプロファイルのモデル候補はエージェントが提示していない場合、切り替えできません`;
}

function getACPModelConfigOption(info: ACPSessionInfo | null): ACPConfigOption | null {
  if (!info?.configOptions?.length) return null;

  const selectors = info.configOptions.filter(option => option.type !== 'boolean');
  const byCategory = selectors.find(option => option.category === 'model');
  if (byCategory) return byCategory;

  return selectors.find(option => {
    const haystack = [option.id, option.key, option.name, option.description]
      .filter((value): value is string => typeof value === 'string')
      .join(' ')
      .toLowerCase();
    return /\bmodel\b/.test(haystack) || haystack.includes('modelid');
  }) ?? null;
}

function getACPEffortConfigOption(info: ACPSessionInfo | null): ACPConfigOption | null {
  if (!info?.configOptions?.length) return null;

  const selectors = info.configOptions.filter(option => option.type !== 'boolean');
  const byCategory = selectors.find(option => option.category?.toLowerCase() === 'effort');
  if (byCategory) return byCategory;

  return selectors.find(option => {
    const haystack = [option.id, option.key, option.name, option.description]
      .filter((value): value is string => typeof value === 'string')
      .join(' ')
      .toLowerCase();
    return /\b(effort|reasoning effort)\b/.test(haystack);
  }) ?? null;
}

function flattenACPModelOptions(options: unknown, knownModels?: ACPSessionInfo['knownModels']): ACPModelOption[] {
  if (!Array.isArray(options)) return [];

  const flattened: ACPModelOption[] = [];
  const knownName = (id: string) => knownModels?.find(model => model.id === id)?.name;
  for (const item of options) {
    if (typeof item === 'string') {
      flattened.push({ value: item, label: knownName(item) || item });
      continue;
    }

    if (!item || typeof item !== 'object') continue;
    const record = item as Record<string, unknown>;

    if (Array.isArray(record.options)) {
      const groupName = formatACPModelValue(record.name) || formatACPModelValue(record.group) || undefined;
      flattened.push(...flattenACPModelOptions(record.options, knownModels).map(option => ({
        ...option,
        group: option.group ?? groupName,
      })));
      continue;
    }

    const value = formatACPModelValue(record.value);
    if (!value) continue;
    flattened.push({
      value,
      label: formatACPModelValue(record.name) || knownName(value) || value,
      description: formatACPModelValue(record.description) || undefined,
      reasoningEfforts: modelReasoningEfforts(record._meta),
    });
  }

  return flattened;
}

function modelReasoningEfforts(meta: unknown): string[] | undefined {
  const payload = meta as { jetbrains?: { air?: { version?: unknown; reasoningEfforts?: { values?: unknown } } } } | undefined;
  const air = payload?.jetbrains?.air;
  const values = air?.reasoningEfforts?.values;
  if (air?.version === 1 && Array.isArray(values)) {
    return values.filter((value): value is string => typeof value === 'string');
  }
}

function getACPRecommendedValue(option: ACPConfigOption | null) {
  return option?._meta?.jetbrains?.air?.recommendedValue ?? option?.recommendedValue;
}

function configChoiceLabel(label: string, value: string | boolean, option: ACPConfigOption | null) {
  const recommended = value === getACPRecommendedValue(option) ? ' · 推奨' : '';
  const defaultLabel = value === option?.default ? ' · 既定' : '';
  return label + recommended + defaultLabel;
}

export function getACPModelDisplay(info: ACPSessionInfo | null): string | null {
  if (!info) return null;

  const direct =
    formatACPModelValue(info.model) ||
    formatACPModelValue(info.modelId) ||
    formatACPModelValue(info.currentModel) ||
    formatACPModelValue(info.selectedModel) ||
    formatACPModelValue(info.modelInfo);

  if (direct) return info.knownModels?.find(model => model.id === direct)?.name || direct;

  const meta = info._meta;
  const metaModel =
    meta &&
    (
      formatACPModelValue(meta.model) ||
      formatACPModelValue(meta.modelId) ||
      formatACPModelValue(meta.currentModel) ||
      formatACPModelValue(meta.modelInfo)
    );
  if (metaModel) return metaModel;

  const modelOption = getACPModelConfigOption(info);

  if (!modelOption) return null;
  const currentValue = getACPConfigOptionCurrentValue(modelOption);
  const selected = flattenACPModelOptions(modelOption.options, info.knownModels).find(option => option.value === currentValue);
  return selected ? `${selected.label} (${selected.value})` : currentValue;
}

interface SessionTokenUsage {
  total: number;
  input?: number;
  output?: number;
  source: 'reported' | 'estimated';
}

function formatNumber(value: number): string {
  return new Intl.NumberFormat().format(value);
}

function getNumberField(record: Record<string, unknown>, keys: string[]): number | undefined {
  for (const key of keys) {
    const value = record[key];
    if (typeof value === 'number' && Number.isFinite(value)) return value;
    if (typeof value === 'string' && value.trim() !== '') {
      const parsed = Number(value);
      if (Number.isFinite(parsed)) return parsed;
    }
  }
  return undefined;
}

function extractReportedTokenUsage(value: unknown): SessionTokenUsage | null {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null;

  const record = value as Record<string, unknown>;
  const candidates = [
    record.usage,
    record.tokenUsage,
    record.tokens,
    record.modelUsage,
    record._meta,
    value,
  ];

  for (const candidate of candidates) {
    if (!candidate || typeof candidate !== 'object' || Array.isArray(candidate)) continue;
    const usage = candidate as Record<string, unknown>;
    const input = getNumberField(usage, ['inputTokens', 'input_tokens', 'promptTokens', 'prompt_tokens']);
    const output = getNumberField(usage, ['outputTokens', 'output_tokens', 'completionTokens', 'completion_tokens']);
    const total = getNumberField(usage, ['totalTokens', 'total_tokens', 'tokens', 'total']);
    const computedTotal = total ?? ((input ?? 0) + (output ?? 0));

    if (computedTotal > 0) {
      return {
        total: computedTotal,
        input,
        output,
        source: 'reported',
      };
    }
  }

  return null;
}

function estimateMessageTokens(messages: SessionMessage[]): SessionTokenUsage {
  const totalChars = messages.reduce((sum, message) => {
    return sum + (message.content?.length ?? 0) + (message.thought?.length ?? 0);
  }, 0);

  return {
    total: Math.ceil(totalChars / 4),
    source: 'estimated',
  };
}

function aggregateReportedMessageUsage(messages: SessionMessage[]): SessionTokenUsage | null {
  const total = messages.reduce(
    (sum, message) => {
      const usage = extractReportedTokenUsage(message.metadata);
      if (!usage) return sum;
      return {
        total: sum.total + usage.total,
        input: sum.input + (usage.input ?? 0),
        output: sum.output + (usage.output ?? 0),
        count: sum.count + 1,
      };
    },
    { total: 0, input: 0, output: 0, count: 0 }
  );

  if (total.count === 0 || total.total <= 0) return null;
  return {
    total: total.total,
    input: total.input > 0 ? total.input : undefined,
    output: total.output > 0 ? total.output : undefined,
    source: 'reported',
  };
}

function getSessionTokenUsage(info: ACPSessionInfo | null, messages: SessionMessage[]): SessionTokenUsage {
  return extractReportedTokenUsage(info) ?? aggregateReportedMessageUsage(messages) ?? estimateMessageTokens(messages);
}

function getLatestACPUserPromptIndex(prompts: ACPUserPromptInfo[]): number | null {
  return prompts.length > 0 ? prompts[prompts.length - 1].index : null;
}

function withACPHistoryMessageIds(messages: SessionMessage[], userPromptIndex: number): SessionMessage[] {
  return messages.map((message, index) => ({
    ...message,
    id: -((userPromptIndex + 1) * 100000 + index + 1),
  }));
}

interface AgentAPIChatProps {
  sessionId?: string;
}

export default function AgentAPIChat(props: AgentAPIChatProps = {}) {
  const params = useSearchParams();
  const forkId = params.get('acpFork') || undefined;
  return <AgentAPIChatSession key={forkId} {...props} forkId={forkId} />;
}

function AgentAPIChatSession({ sessionId: propSessionId, forkId }: AgentAPIChatProps & { forkId?: string }) {
  const searchParams = useSearchParams();
  const router = useRouter();
  // Use sessionId from props if provided, otherwise fall back to query param
  const sessionId = propSessionId || searchParams.get('session');

  // Create global API client
  const [agentAPI] = useState<ReturnType<typeof createAgentAPIProxyClientFromStorage>>(() => {
    return createAgentAPIProxyClientFromStorage(undefined, forkId);
  });
  const agentAPIRef = useRef<ReturnType<typeof createAgentAPIProxyClientFromStorage>>(agentAPI);

  // Keep ref in sync
  useEffect(() => {
    agentAPIRef.current = agentAPI;
  }, [agentAPI]);

  // Global ACP server mode (POST /acp + GET /acp/sse)
  const [elicitationState, setElicitationState] = useState<{ sessionId: string; requests: ACPElicitation[] } | null>(null);
  const refreshACPCursors = useCallback(() => {
    if (!sessionId) return;
    void agentAPIRef.current?.getACPSessionInfo(sessionId).then(info => {
      if (info) setACPInfo(prev => prev?.sessionId === info.sessionId
        ? { ...prev, cursors: info.cursors, cursorForks: info.cursorForks }
        : prev);
    });
  }, [sessionId]);
  const [acpServerEnabled] = useState(() => !forkId && typeof window !== 'undefined' ? getACPServerEnabled() : false);
  const acpServerClientRef = useRef<ACPServerClient | null>(null);
  useEffect(() => {
    if (acpServerEnabled) {
      const client = createACPServerClientFromStorage();
      acpServerClientRef.current = client;
      client.initialize().catch(err => console.warn('[ACP] initialize handshake failed:', err));
    }
  }, [acpServerEnabled]);

  // Initialize push notifications
  useEffect(() => {
    pushNotificationManager.initialize().catch(console.error);
  }, []);
  
  const [historyRevision, setHistoryRevision] = useState(0);
  const [rewindNoticeSession, setRewindNoticeSession] = useState<string | null>(null);
  const lastRewindRef = useRef<{ sessionId: string | null; cursorId: string } | null>(null);
  const refreshAfterRewind = useCallback((cursorId: string) => {
    if (lastRewindRef.current?.sessionId === sessionId && lastRewindRef.current.cursorId === cursorId) return;
    lastRewindRef.current = { sessionId, cursorId };
    setRewindNoticeSession(sessionId);
    acpEventSourceRef.current?.close();
    acpEventSourceRef.current = null;
    setHistoryRevision(revision => revision + 1);
  }, [sessionId]);

  // Initialize chat when agentAPI is ready - optimized for faster loading
  useEffect(() => {
    if (agentAPI && sessionId) {
      // Reset initial load flag when session changes
      setIsInitialLoadComplete(false);
      setIsStarting(true);
      setIsResuming(false);
      setIsConnected(false);
      setAgentStatus(null);
      setAgentType(null);
      setMessages([]);
      setACPInfo(null);
      setACPUserPrompts([]);
      setLoadedACPStartPromptIndex(null);
      setMessageSSEConnectionStatus('connecting');
      // Clear any pending retry timer
      if (retryTimerRef.current) {
        clearTimeout(retryTimerRef.current);
        retryTimerRef.current = null;
      }

      const initializeChat = async () => {
        console.log(`[ACP] initializeChat called (sessionId=${sessionId}, existingACPInfo=${JSON.stringify(acpInfo)}, hasExistingEventSource=${!!acpEventSourceRef.current})`);
        try {
          setError(null);
          setIsConnected(true); // Set connected immediately for better UX

          if (sessionId) {
            // ── ACP session detection ───────────────────────────────────────
            // Try GET /{sessionId}/session first. If it succeeds, this is an
            // ACP-transport session – use SSE + JSON-RPC instead of polling.
            if (agentAPIRef.current) {
              // Shared callback object used for both normal ACP and early-ACP-fallback paths.
              const acpCallbacks = {
                  onRewind: refreshAfterRewind,
                  onSessionReset: (id: string) => {
                    setMessages([]);
                    setACPInfo(info => ({ ...info, sessionId: id, status: info?.status ?? 'ready', protocolVersion: 2 }));
                  },
                  onMessage: (msg: SessionMessage) => {
                    setMessages(prev => [...prev, msg]);
                  },
                  onChunk: (msgId: number, text: string) => {
                    setMessages(prev => prev.map(m =>
                      m.id === msgId ? { ...m, content: m.content + text } : m
                    ));
                  },
                  onImageChunk: (msgId: number, image: { mimeType: string; data: string }) => {
                    setMessages(prev => prev.map(m =>
                      m.id === msgId ? { ...m, images: [...(m.images ?? []), image] } : m
                    ));
                  },
                  onThoughtChunk: (msgId: number, thought: string) => {
                    setMessages(prev => prev.map(m =>
                      m.id === msgId ? { ...m, thought: (m.thought ?? '') + thought } : m
                    ));
                  },
                  onToolUpdate: (toolCallId: string, status: string) => {
                    setMessages(prev => prev.map(m =>
                      m.toolUseId === toolCallId
                        ? { ...m, content: JSON.stringify({ ...JSON.parse(m.content || '{}'), _status: status }) }
                        : m
                    ));
                  },
                  onToolInputUpdate: (toolCallId: string, input: unknown, title?: string, locations?: Array<{ path: string; line?: number }>) => {
                    setMessages(prev => prev.map(m => {
                      if (m.toolUseId !== toolCallId) return m;
                      try {
                        const toolObj = JSON.parse(m.content || '{}');
                        return { ...m, content: JSON.stringify({
                          ...toolObj,
                          input,
                          ...(title != null ? { title } : {}),
                          ...(locations != null ? { locations } : {}),
                        })};
                      } catch { return m; }
                    }));
                  },
                  onModeUpdate: (modeId: string) => {
                    console.log('[ACP] current_mode_update:', modeId);
                  },
                  onConfigOptionsUpdate: (configOptions: ACPConfigOption[]) => {
                    applyACPConfigOptions(configOptions);
                  },
                  onCursorUpdate: refreshACPCursors,
                  onElicitationState: (requests: ACPElicitation[]) => setElicitationState({ sessionId, requests }),
                  onPermissionState: (requests: ACPPermission[]) => setPermissionState({ sessionId, requests }),
                  onPermission: (action: PendingAction, rpcId: number, owner?: string) => receivePermission(sessionId, { action, rpcId, sessionId: owner }),
                  onConnectionOpen: () => {
                    setMessageSSEConnectionStatus('connected');
                    refreshACPCursors();
                  },
                  onConnectionConnecting: () => {
                    setMessageSSEConnectionStatus('connecting');
                  },
                  onConnectionClosed: () => {
                    setMessageSSEConnectionStatus('connecting');
                  },
                  onError: (err: Event | Error) => {
                    console.error('[ACP] SSE error callback (from AgentAPIChat):', err);
                  },
              };

              const subscribeToACPStatus = () => {
                acpStatusEventSourceRef.current?.close();
                acpStatusEventSourceRef.current = agentAPIRef.current!.subscribeToACPStatus(
                  sessionId,
                  status => {
                    setAgentStatus(status);
                    if (status.status !== 'running') {
                      void agentAPIRef.current?.getACPMessageHistory(sessionId, '').then(result => {
                        setACPUserPrompts(result.userPrompts);
                        setLoadedACPStartPromptIndex(prev => prev ?? result.userPromptIndex ?? getLatestACPUserPromptIndex(result.userPrompts));
                      });
                    }
                  },
                  err => console.warn('[ACP] Status SSE error:', err),
                );
              };

              // Every request to an outbound-only session crosses the direct-runtime
              // tunnel. Start bridge detection and history together, but defer the
              // legacy status request until we know there is no ACP bridge. A status
              // request is redundant for ACP and otherwise competes with the much
              // larger history response.
              let historyError: unknown = null;
              const historyPromise = agentAPIRef.current
                .getACPMessageHistory(sessionId, '')
                .catch((err) => {
                  historyError = err;
                  return null;
                });
              // Open the real subscription as the ACP fast-path probe. Incoming
              // events stay buffered until history is installed, so a concurrent
              // history response cannot overwrite live updates.
              // Fork prompts require the child session ID before the composer becomes usable.
              const initializationSubscription = !acpServerEnabled && !forkId
                ? agentAPIRef.current.subscribeToACPSessionEventsForInitialization(
                    sessionId,
                    {
                      ...acpCallbacks,
                      onCommandsUpdate: (commands) => {
                        console.log('[ACP] available_commands_update:', commands);
                      },
                    }
                  )
                : null;
              if (initializationSubscription) {
                acpEventSourceRef.current?.close();
                acpEventSourceRef.current = initializationSubscription;
              }

              // The proxy-local SSE handshake is usually much faster than asking
              // the remote bridge for session metadata. Use it as the fast path,
              // while retaining GET /session as the compatibility fallback and to
              // hydrate the full ACP session information.
              const acpAvailable = await (initializationSubscription?.opened ?? Promise.resolve(false));
              if (initializationSubscription && !acpAvailable) {
                initializationSubscription.close();
                if (acpEventSourceRef.current === initializationSubscription) {
                  acpEventSourceRef.current = null;
                }
              }
              const info = acpAvailable
                ? { sessionId: '', status: 'running' as const }
                : await agentAPIRef.current.getACPSessionInfo(sessionId);
              if (info) {
                console.log(`[ACP] initializeChat: ACP session detected (acpSessionId=${info.sessionId}), previous acpInfo=${JSON.stringify(acpInfo)}`);
                setACPInfo(info);
                setAgentType('acp');
                subscribeToACPStatus();
                if (acpAvailable) {
                  // The probe already established that this is an ACP session.
                  // Fetch metadata only after history has finished so it cannot
                  // contend with the request that unblocks the initial render.
                  void historyPromise.then(() => agentAPIRef.current?.getACPSessionInfo(sessionId)).then(fullInfo => {
                    if (fullInfo) setACPInfo(fullInfo);
                  });
                }
                // Always fetch history from the per-session bridge.
                // We always use the per-session SSE (which does NOT replay history),
                // so there is no risk of duplicates from SSE replay.
                // External session managers may add noticeable tunnel latency, so
                // bridge detection and history were started in parallel above.
                const historyResult = await historyPromise;
                if (!historyResult) {
                  // Preserve structured proxy errors such as session_resuming so
                  // the outer initializer can render the recovery screen.
                  throw historyError ?? new Error('Failed to restore ACP message history');
                }
                setMessages(historyResult.messages);
                setACPUserPrompts(historyResult.userPrompts);
                if (historyResult.lastSuccessfulRewindCursorId) {
                  lastRewindRef.current = { sessionId, cursorId: historyResult.lastSuccessfulRewindCursorId };
                }
                setLoadedACPStartPromptIndex(historyResult.userPromptIndex ?? getLatestACPUserPromptIndex(historyResult.userPrompts));
                console.log(`[ACP] initializeChat: restored ${historyResult.messages.length} messages from bridge history`);

                setHasMoreMessages(false);
                setIsInitialLoadComplete(true);
                setIsStarting(false);

                // Keep the successful fast-path SSE as the real subscription and
                // release only events newer than the history snapshot.
                if (initializationSubscription && acpAvailable) {
                  initializationSubscription.resumeAfterHistory(historyResult.lastEventId);
                } else if (acpServerEnabled && acpServerClientRef.current) {
                  setMessageSSEConnectionStatus('connecting');
                  acpEventSourceRef.current = acpServerClientRef.current.subscribeToEvents(
                    sessionId,
                    acpCallbacks,
                    historyResult.lastEventId
                  );
                } else {
                  setMessageSSEConnectionStatus('connecting');
                  acpEventSourceRef.current = agentAPIRef.current.subscribeToACPSessionEvents(
                    sessionId,
                    info.sessionId,
                    {
                      ...acpCallbacks,
                      onCommandsUpdate: (commands) => {
                        console.log('[ACP] available_commands_update:', commands);
                      },
                    },
                    historyResult.lastEventId
                  );
                }
                return;
              } else if (acpServerEnabled && acpServerClientRef.current) {
                // Bridge pod not ready yet, but ACP server mode is enabled.
                // Enter ACP mode immediately to suppress polling; the SSE client
                // will reconnect automatically once the bridge comes up.
                console.log(`[ACP] initializeChat: bridge not ready, entering early ACP mode (sessionId=${sessionId})`);
                setACPInfo({ sessionId: '', status: 'running' });
                setAgentType('acp');
                subscribeToACPStatus();
                setIsInitialLoadComplete(true);
                setIsStarting(false);

                if (!acpEventSourceRef.current) {
                  setMessageSSEConnectionStatus('connecting');
                  acpEventSourceRef.current = acpServerClientRef.current.subscribeToEvents(sessionId, acpCallbacks);
                }
                return;
              } else if (forkId) {
                setError('ACP の分岐を開けませんでした。');
                setIsStarting(false);
                return;
              } else {
                // For claude-acp / codex-acp per-session bridge (not ACP server mode):
                // getACPSessionInfo returned null, but the session might be an ACP
                // session whose bridge is still starting. Check agent_type via session status.
                try {
                  // Only legacy/non-ready sessions need a separate status request.
                  // For an established ACP bridge it is redundant and competes with
                  // the (often much larger) history response over the runtime tunnel.
                  const statusPromise = agentAPIRef.current
                    .getSessionStatus(sessionId)
                    .catch(() => null);
                  const statusResult = await statusPromise;
                  if (!statusResult) throw new Error('Session status is unavailable');
                  setAgentStatus({ ...statusResult, status: normalizeAgentStatus(statusResult.status) });
                  if (isACPAgentType(statusResult.agent_type)) {
                    if (statusResult.status === 'error') {
                      const detail = statusResult.message || '不明なエラー';
                      setError(`セッションの起動に失敗しました: ${detail}`);
                      setIsStarting(false);
                      return;
                    }
                    // Bridge not ready yet — wait and retry
                    console.log(`[ACP] initializeChat: ${statusResult.agent_type} bridge not ready, retrying (sessionId=${sessionId})`);
                    setIsStarting(true);
                    retryTimerRef.current = setTimeout(initializeChat, 2000);
                    return;
                  }
                } catch {
                  // Status check failed (e.g. session provisioning race condition) — fall through
                }
              }

            }

            // Session-based connection: load latest messages
            try {
              if (!agentAPIRef.current) return;
              // Fetch only the latest 50 messages initially (direction: tail gets most recent)
              const sessionMessagesResponse = await agentAPIRef.current.getSessionMessages(sessionId, {
                limit: 50,
                direction: 'tail'
              });

              // Validate and safely handle session messages response
              if (!isValidSessionMessageResponse(sessionMessagesResponse)) {
                console.warn('Invalid session messages response structure:', sessionMessagesResponse);
              }

              // Store latest messages
              const fetchedMessages = sessionMessagesResponse?.messages || [];
              setMessages(fetchedMessages);

              // Check if there are more messages using hasMore field or total count
              const hasMore = sessionMessagesResponse?.hasMore ??
                             (sessionMessagesResponse?.total ? sessionMessagesResponse.total > fetchedMessages.length : false);
              setHasMoreMessages(hasMore);
              setError(null);
              setIsStarting(false);

              // Mark initial load as complete
              setIsInitialLoadComplete(true);

              // Scroll to bottom after messages are loaded
              setTimeout(() => {
                messagesEndRef.current?.scrollIntoView({ behavior: 'auto' });
              }, 100);

              return;
            } catch (err) {
              console.error('Failed to load session messages:', err);
              setIsConnected(false); // Only set disconnected on actual error
              if (err instanceof AgentAPIProxyError && (err.status === 404 || err.status === 502 || err.status === 503)) {
                setIsResuming((current) => current || err.code === 'session_resuming');
                // 404: セッションがまだセッションマネージャーに登録されていない可能性がある（プロビジョニング中の race condition）
                // 502/503: サービス起動中の可能性がある
                // いずれの場合もプロビジョナーのステータスを確認してから再試行
                if (agentAPIRef.current) {
                  try {
                    const provStatus = await agentAPIRef.current.getSessionStatus(sessionId);
                    if (provStatus.status === 'error') {
                      // プロビジョナーが恒久的に失敗した場合は再試行を停止してエラーを表示
                      const detail = provStatus.message || '不明なエラー';
                      setError(`セッションの起動に失敗しました: ${detail}`);
                      setIsStarting(false);
                      return;
                    }
                  } catch {
                    // ステータス確認に失敗した場合は通常の再試行を続行
                  }
                }
                setIsStarting(true);
                retryTimerRef.current = setTimeout(initializeChat, 2000);
                return;
              }
              if (err instanceof AgentAPIProxyError) {
                setError(`セッションメッセージの読み込みに失敗しました: ${err.message} (セッション: ${sessionId})`);
              } else {
                setError(`セッション ${sessionId} への接続に失敗しました`);
              }
              return;
            }
          } else {
            setError('No session ID provided. Please provide a session ID to connect.');
            setIsConnected(false);
            return;
          }
        } catch (err) {
          console.error('Failed to initialize chat:', err);
          setIsConnected(false);
          if (err instanceof AgentAPIProxyError && (err.status === 404 || err.status === 502 || err.status === 503)) {
            setIsResuming((current) => current || err.code === 'session_resuming');
            // サービス起動中またはセッション登録中の可能性があるため、処理中として扱い再試行
            setIsStarting(true);
            retryTimerRef.current = setTimeout(initializeChat, 2000);
            return;
          }
          if (err instanceof AgentAPIProxyError && err.status === 423) {
            setError('セッションは停止中、または設定を再読み込み中です。セッション一覧で進行状況を確認し、停止中の場合は「設定を再読み込みして再起動」を選んでください。');
            return;
          }
          if (err instanceof AgentAPIProxyError) {
            setError(`接続に失敗しました: ${err.message}`);
          } else {
            setError('AgentAPI Proxyへの接続に失敗しました');
          }
        }
      };

      // Use setTimeout to defer heavy initialization
      const timeoutId = setTimeout(initializeChat, 0);
      return () => {
        clearTimeout(timeoutId);
        if (retryTimerRef.current) {
          clearTimeout(retryTimerRef.current);
          retryTimerRef.current = null;
        }
      };
    }
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId, agentAPI, acpServerEnabled, forkId, refreshACPCursors, historyRevision, refreshAfterRewind]);

  const [messages, setMessages] = useState<SessionMessage[]>([]);
  const [hasMoreMessages, setHasMoreMessages] = useState(true);
  const [isLoadingMore, setIsLoadingMore] = useState(false);
  const [isInitialLoadComplete, setIsInitialLoadComplete] = useState(false);
  const [inputValue, setInputValue] = useState('');
  const messageInputRef = useRef<HTMLTextAreaElement>(null);
  const imageInputRef = useRef<HTMLInputElement>(null);
  const [attachedImages, setAttachedImages] = useState<Array<{
    name: string;
    mimeType: string;
    data: string;
  }>>([]);
  const [isLoading, setIsLoading] = useState(false);
  const [fontSettings, setFontSettings] = useState<FontSettings>(() => getFontSettings());
  const [agentStatus, setAgentStatus] = useState<AgentStatus | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [isConnected, setIsConnected] = useState(false);
  const [messageSSEConnectionStatus, setMessageSSEConnectionStatus] = useState<MessageSSEConnectionStatus>('connecting');
  const [isStarting, setIsStarting] = useState(false);
  const [isResuming, setIsResuming] = useState(false);
  const retryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const [shouldAutoScroll, setShouldAutoScroll] = useState(true);
  const [hasNewMessages, setHasNewMessages] = useState(false);
  const [showControlPanel, setShowControlPanel] = useState(false);
  const [selectedHerdrTerminal, setSelectedHerdrTerminal] = useState('');
  const [isHerdrActionPending, setIsHerdrActionPending] = useState(false);
  const [herdrRefreshToken, setHerdrRefreshToken] = useState(0);
  const [showSecretModal, setShowSecretModal] = useState(false);
  const [secretValue, setSecretValue] = useState('');
  const [secretLifetime, setSecretLifetime] = useState(600);
  const [isRegisteringSecret, setIsRegisteringSecret] = useState(false);
  const [sessionSecrets, setSessionSecrets] = useState<SessionSecretMetadata[]>([]);
  const [isLoadingSessionSecrets, setIsLoadingSessionSecrets] = useState(false);
  const [secretFeedback, setSecretFeedback] = useState<string | null>(null);
  const [isDeleting, setIsDeleting] = useState(false);
  const [sidebarVisible, setSidebarVisible] = useState(false); // initialized via effect

  useEffect(() => {
    if (isInitialLoadComplete) setIsResuming(false);
  }, [isInitialLoadComplete]);

  useEffect(() => {
    setSelectedHerdrTerminal('');
  }, [sessionId]);

  // Restore sidebar visibility from localStorage after mount
  useEffect(() => {
    const saved = localStorage.getItem(SIDEBAR_VISIBLE_KEY);
    setSidebarVisible(saved !== 'false');
  }, []);

  const toggleSidebar = useCallback(() => {
    setSidebarVisible(prev => {
      const next = !prev;
      localStorage.setItem(SIDEBAR_VISIBLE_KEY, String(next));
      return next;
    });
  }, []);
  const [templates, setTemplates] = useState<MessageTemplate[]>([]);
  const [showTemplates, setShowTemplates] = useState(false);
  const [recentMessages, setRecentMessages] = useState<string[]>([]);
  const [showTemplateModal, setShowTemplateModal] = useState(false);
  const [showComposerMenu, setShowComposerMenu] = useState(false);
  const [showPRLinks, setShowPRLinks] = useState(false);
  const [sessionAnnotations, setSessionAnnotations] = useState<SessionAnnotations | undefined>();
  const [sessionModelOptions, setSessionModelOptions] = useState<string[]>([]);

  // Annotations decorate the header but are not needed to display the chat.
  // Defer their full session search until message history is visible so the
  // critical content request does not compete for the backend's single CPU.
  useEffect(() => {
    if (!isInitialLoadComplete || !sessionId) return;
    const timeoutId = setTimeout(() => {
      void agentAPIRef.current.search({ limit: 100 })
        .then(response => {
          const session = getSessionFromList(response.sessions, sessionId);
          setSessionAnnotations(session?.annotations);
          setSessionModelOptions(session?.model_options ?? []);
          lastSessionAnnotationLoadTimeRef.current = Date.now();
        })
        .catch(err => console.warn('Failed to load session annotations:', err));
    }, 500);
    return () => clearTimeout(timeoutId);
  }, [isInitialLoadComplete, sessionId]);

  const [showFontSettings, setShowFontSettings] = useState(false);
  const [showSessionInfo, setShowSessionInfo] = useState(false);
  const [agentType, setAgentType] = useState<string | null>(null);
  const [pendingQuestion, setPendingQuestion] = useState<{ sessionId: string; action: PendingAction } | null>(null);

  // ACP session state
  const [acpInfo, setACPInfo] = useState<ACPSessionInfo | null>(null);
  const [selectedCursor, setSelectedCursor] = useState('');
  const [forkPending, setForkPending] = useState(false);
  const [forkError, setForkError] = useState('');
  const forkableCursors = acpInfo?.cursors?.filter(cursor => cursor.fork) ?? [];
  const forkCursor = selectedCursor || forkableCursors.at(-1)?.cursorId;
  const canForkSelectedCursor = forkableCursors.some(cursor => cursor.cursorId === forkCursor);
  function openFork(id?: string) {
    const query = new URLSearchParams(searchParams.toString());
    if (id) query.set('acpFork', id);
    else query.delete('acpFork');
    const search = query.toString();
    router.push(`${window.location.pathname}${search ? `?${search}` : ''}`);
  }
  const [workspaceName, setWorkspaceName] = useState('');
  const [creatingWorkspace, setCreatingWorkspace] = useState(false);
  const [workspaceSaved, setWorkspaceSaved] = useState(false);
  const forkRequest = useRef<AbortController | null>(null);
  useEffect(() => () => forkRequest.current?.abort(), [sessionId, forkId]);

  async function forkConversation(asWorkspace = false) {
    if (!sessionId || !acpInfo?.sessionId || !agentAPIRef.current || !forkCursor || !canForkSelectedCursor || forkPending) return;
    const request = new AbortController();
    forkRequest.current = request;
    setForkPending(true);
    setForkError('');
    try {
      setWorkspaceSaved(false);
      const child = await agentAPIRef.current.forkACPSession(sessionId, acpInfo.sessionId, forkCursor);
      const client = createAgentAPIProxyClientFromStorage(undefined, child.forkId);
      const info = await client.waitForACPFork(sessionId, request.signal);
      if (request.signal.aborted) return;
      if (info?.sessionId !== child.sessionId) {
        setForkError('分岐した会話に接続できませんでした。');
        return;
      }
      if (asWorkspace) {
        await client.saveForkAsWorkspace(sessionId, child.forkId, workspaceName.trim());
        setWorkspaceSaved(true);
        setCreatingWorkspace(false);
        setWorkspaceName('');
      } else {
        openFork(child.forkId);
      }
    } catch {
      if (request.signal.aborted) return;
      setForkError(asWorkspace ? 'ワークスペースを作成できませんでした。' : 'このチェックポイントから分岐できませんでした。');
      refreshACPCursors();
    } finally {
      forkRequest.current = null;
      setForkPending(false);
    }
  }
  const acpModelConfigOption = useMemo(() => getACPModelConfigOption(acpInfo), [acpInfo]);
  const acpModelConfigId = useMemo(() => getACPConfigOptionId(acpModelConfigOption ?? undefined), [acpModelConfigOption]);
  // Fall back to the conventional config id so sessions whose agent does not
  // advertise a model option can still switch to an advertised/configured model.
  const acpModelConfigIdForUpdate = acpModelConfigId ?? (acpInfo ? ACP_MODEL_CONFIG_ID_FALLBACK : null);
  const acpKnownModels = acpInfo?.knownModels;
  const acpAgentModelOptions = useMemo(
    () => flattenACPModelOptions(acpModelConfigOption?.options, acpKnownModels),
    [acpModelConfigOption, acpKnownModels],
  );
  // Only these values are guaranteed to be accepted by the agent. ACP agents
  // validate the model against their own option list, so values that come from
  // the session profile alone may be rejected with -32602.
  const acpProfileModelOptions = useMemo(() => {
    const known = new Set(acpAgentModelOptions.map(option => option.value));
    const options: ACPModelOption[] = [];
    for (const model of sessionModelOptions) {
      const value = model.trim();
      if (!value || known.has(value)) continue;
      known.add(value);
      options.push({ value, label: value, group: ACP_PROFILE_MODEL_GROUP });
    }
    return options;
  }, [acpAgentModelOptions, sessionModelOptions]);
  // The session profile can contribute extra candidates. Agent-advertised
  // options come first because they carry labels/descriptions; user-configured
  // values that the agent does not advertise are appended.
  const acpModelOptions = useMemo(
    () => [...acpAgentModelOptions, ...acpProfileModelOptions],
    [acpAgentModelOptions, acpProfileModelOptions]
  );
  const acpCurrentModelValue = useMemo(
    () =>
      getACPConfigOptionCurrentValue(acpModelConfigOption ?? undefined) ??
      formatACPModelValue(acpInfo?.model) ??
      null,
    [acpModelConfigOption, acpInfo]
  );
  const acpModelDisplay = useMemo(() => getACPModelDisplay(acpInfo), [acpInfo]);
  const [selectedACPModel, setSelectedACPModel] = useState('');
  const acpSelectedModel = acpModelOptions.find(option => option.value === selectedACPModel);
  const acpModelSelectGroups = useMemo(() => {
    const groups: { name: string; options: ACPModelOption[] }[] = [];
    for (const option of acpModelOptions) {
      const name = option.group ?? '';
      const last = groups[groups.length - 1];
      if (last && last.name === name) {
        last.options.push(option);
      } else {
        groups.push({ name, options: [option] });
      }
    }
    return groups;
  }, [acpModelOptions]);
  const [isSettingACPModel, setIsSettingACPModel] = useState(false);
  const [acpModelMessage, setACPModelMessage] = useState<string | null>(null);
  const acpEffortConfigOption = useMemo(() => getACPEffortConfigOption(acpInfo), [acpInfo]);
  const acpEffortConfigId = useMemo(() => getACPConfigOptionId(acpEffortConfigOption ?? undefined), [acpEffortConfigOption]);
  const acpEffortOptions = useMemo(() => flattenACPModelOptions(acpEffortConfigOption?.options), [acpEffortConfigOption]);
  const acpCurrentEffortValue = useMemo(() => getACPConfigOptionCurrentValue(acpEffortConfigOption ?? undefined), [acpEffortConfigOption]);
  const [selectedACPEffort, setSelectedACPEffort] = useState('');
  const [isSettingACPEffort, setIsSettingACPEffort] = useState(false);
  const [acpEffortMessage, setACPEffortMessage] = useState<string | null>(null);
  const [pendingACPBooleanId, setPendingACPBooleanId] = useState<string | null>(null);
  const [acpBooleanError, setACPBooleanError] = useState<string | null>(null);
  const isACPSession = !!acpInfo || isACPAgentType(agentType) || acpServerEnabled;
  const isMessageSSEConnected = !isACPSession || messageSSEConnectionStatus === 'connected';
  const isConnectionStatusConnected = isConnected && isMessageSSEConnected;
  const connectionStatusLabel = isConnectionStatusConnected ? 'Connected' : 'Connecting';
  const connectionStatusTextClass = isConnectionStatusConnected
    ? 'text-green-600 dark:text-green-400'
    : 'text-yellow-600 dark:text-yellow-400';
  const connectionStatusDotClass = isConnectionStatusConnected ? 'bg-green-500' : 'bg-yellow-500';
  const tokenUsage = useMemo(() => getSessionTokenUsage(acpInfo, messages), [acpInfo, messages]);
  const terminalsByTool = useMemo(() => displayTerminalsByTool(messages), [messages]);
  const timeline = useMemo(() => sessionEventMessages(visiblePlanMessages(messages)), [messages]);
  const foreground = useMemo(() => messages.reduce<SessionMessage["acpForeground"]>(
    (last, message) => message.acpForeground ?? last, undefined,
  ), [messages]);
  const foregroundRunning = foreground
    ? foreground.state !== 'idle' && foreground.state !== 'suspended'
    : agentStatus?.status === 'running';
  const canStopForeground = foreground
    ? foreground.state === 'running' || foreground.state === 'requires_action'
    : foregroundRunning;
  const relatedLinks = useMemo(() => getRelatedLinks(sessionAnnotations), [sessionAnnotations]);
  const [permissionState, setPermissionState] = useState<{ sessionId: string; requests: ACPPermission[] } | null>(null);
  const receivePermission = useCallback((sessionId: string, request: ACPPermission) => {
    setPermissionState(previous => ({
      sessionId,
      requests: [
        ...(previous?.sessionId === sessionId ? previous.requests.filter(item => item.rpcId !== request.rpcId) : []),
        request,
      ],
    }));
  }, []);
  const [acpUserPrompts, setACPUserPrompts] = useState<ACPUserPromptInfo[]>([]);
  const [isLoadingACPPromptHistory, setIsLoadingACPPromptHistory] = useState(false);
  const [loadedACPStartPromptIndex, setLoadedACPStartPromptIndex] = useState<number | null>(null);
  const [acpPullDistance, setACPPullDistance] = useState(0);
  const acpNextPromptId = useRef(1);
  const acpEventSourceRef = useRef<{ close: () => void } | null>(null);
  const acpStatusEventSourceRef = useRef<{ close: () => void } | null>(null);
  const loadedACPStartPromptIndexRef = useRef<number | null>(null);
  const acpPullStartYRef = useRef<number | null>(null);
  const acpPullTrackingRef = useRef(false);
  const acpPullDistanceRef = useRef(0);

  const messagesEndRef = useRef<HTMLDivElement>(null);
  const messagesContainerRef = useRef<HTMLDivElement>(null);
  const messagesTopRef = useRef<HTMLDivElement>(null);
  const prevMessagesLengthRef = useRef(0);
  const prevAgentStatusRef = useRef<AgentStatus | null>(null);
  const lastLoadTimeRef = useRef<number>(0);
  const lastSessionAnnotationLoadTimeRef = useRef<number>(0);
  const acpPullThreshold = 72;

  useEffect(() => {
    loadedACPStartPromptIndexRef.current = loadedACPStartPromptIndex;
  }, [loadedACPStartPromptIndex]);

  useEffect(() => {
    if (isACPSession) {
      setShowControlPanel(false);
    } else {
      setShowSessionInfo(false);
    }
  }, [isACPSession]);

  useEffect(() => {
    setSelectedACPModel(acpCurrentModelValue ?? '');
    setACPModelMessage(null);
  }, [acpCurrentModelValue, acpModelConfigIdForUpdate]);

  useEffect(() => {
    setSelectedACPEffort(acpCurrentEffortValue ?? '');
    setACPEffortMessage(null);
  }, [acpCurrentEffortValue, acpEffortConfigId]);

  const applyACPConfigOptions = useCallback((configOptions: ACPConfigOption[]) => {
    setACPInfo(prev => {
      if (!prev) return prev;
      return {
        ...prev,
        configOptions,
      };
    });
  }, []);

  const loadPreviousACPTurn = useCallback(async () => {
    if (!sessionId || !agentAPIRef.current) return;
    const acpSessionId = acpInfo?.sessionId;
    if (!acpSessionId) return;
    if (isLoadingACPPromptHistory) return;

    const currentStartIndex = loadedACPStartPromptIndexRef.current ?? getLatestACPUserPromptIndex(acpUserPrompts);
    if (currentStartIndex === null || currentStartIndex <= 0) return;
    const previousPromptIndex = currentStartIndex - 1;
    const container = messagesContainerRef.current;
    const previousScrollHeight = container?.scrollHeight ?? 0;
    const previousScrollTop = container?.scrollTop ?? 0;
    const restoreScrollPosition = () => {
      requestAnimationFrame(() => {
        requestAnimationFrame(() => {
          if (!container) return;
          const scrollDiff = container.scrollHeight - previousScrollHeight;
          container.scrollTop = previousScrollTop + scrollDiff;
        });
      });
    };

    setIsLoadingACPPromptHistory(true);
    try {
      const result = await agentAPIRef.current.getACPMessageHistory(
        sessionId,
        acpSessionId,
        previousPromptIndex
      );
      const olderMessages = withACPHistoryMessageIds(result.messages, previousPromptIndex);
      setMessages(prev => [...olderMessages, ...prev]);
      setACPUserPrompts(result.userPrompts);
      setLoadedACPStartPromptIndex(previousPromptIndex);
      setHasMoreMessages(false);
      restoreScrollPosition();
    } catch (err) {
      console.warn('[ACP] Failed to load previous prompt history:', err);
    } finally {
      setIsLoadingACPPromptHistory(false);
    }
  }, [sessionId, acpInfo?.sessionId, acpUserPrompts, isLoadingACPPromptHistory]);

  const canLoadPreviousACPTurn = useCallback(() => {
    if (!isACPSession || acpUserPrompts.length <= 1 || isLoadingACPPromptHistory) return false;
    const currentStartIndex = loadedACPStartPromptIndexRef.current ?? getLatestACPUserPromptIndex(acpUserPrompts);
    return currentStartIndex !== null && currentStartIndex > 0;
  }, [isACPSession, acpUserPrompts, isLoadingACPPromptHistory]);

  const handleMessagesTouchStart = useCallback((event: TouchEvent<HTMLDivElement>) => {
    const container = messagesContainerRef.current;
    if (!container || container.scrollTop > 0 || !canLoadPreviousACPTurn()) {
      acpPullTrackingRef.current = false;
      acpPullStartYRef.current = null;
      return;
    }
    acpPullTrackingRef.current = true;
    acpPullStartYRef.current = event.touches[0]?.clientY ?? null;
  }, [canLoadPreviousACPTurn]);

  const handleMessagesTouchMove = useCallback((event: TouchEvent<HTMLDivElement>) => {
    if (!acpPullTrackingRef.current || acpPullStartYRef.current === null) return;
    const container = messagesContainerRef.current;
    if (!container || container.scrollTop > 0) return;

    const currentY = event.touches[0]?.clientY;
    if (currentY === undefined) return;
    const delta = currentY - acpPullStartYRef.current;
    if (delta <= 0) {
      acpPullDistanceRef.current = 0;
      setACPPullDistance(0);
      return;
    }

    const distance = Math.min(delta * 0.55, 96);
    acpPullDistanceRef.current = distance;
    setACPPullDistance(distance);
    if (distance > 8) {
      event.preventDefault();
    }
  }, []);

  const finishMessagesPull = useCallback(() => {
    const shouldLoad = acpPullTrackingRef.current && acpPullDistanceRef.current >= acpPullThreshold;
    acpPullTrackingRef.current = false;
    acpPullStartYRef.current = null;
    acpPullDistanceRef.current = 0;
    setACPPullDistance(0);
    if (shouldLoad) {
      void loadPreviousACPTurn();
    }
  }, [loadPreviousACPTurn]);

  const setACPConfigOption = useCallback(async (configId: string, value: string | boolean) => {
    if (!sessionId) throw new Error('Session unavailable');
    if (acpServerEnabled && acpServerClientRef.current) {
      return acpServerClientRef.current.setSessionConfigOption(sessionId, configId, value);
    }
    if (!acpInfo?.sessionId || !agentAPIRef.current) throw new Error('ACP session unavailable');
    return agentAPIRef.current.setACPSessionConfigOption(sessionId, acpInfo.sessionId, configId, value);
  }, [sessionId, acpServerEnabled, acpInfo?.sessionId]);

  const handleSetACPBoolean = async (configId: string, value: boolean) => {
    setPendingACPBooleanId(configId);
    setACPBooleanError(null);
    try {
      const result = await setACPConfigOption(configId, value);
      applyACPConfigOptions(result.configOptions);
    } catch (err) {
      setACPBooleanError(err instanceof Error ? err.message : '設定を更新できませんでした');
    } finally {
      setPendingACPBooleanId(null);
    }
  };

  const handleSetACPModel = useCallback(async () => {
    if (!sessionId || !acpModelConfigIdForUpdate || !selectedACPModel) return;
    if (selectedACPModel === acpCurrentModelValue) return;

    setIsSettingACPModel(true);
    setACPModelMessage(null);

    try {
      const result = await setACPConfigOption(acpModelConfigIdForUpdate, selectedACPModel);

      if (result?.configOptions) {
        applyACPConfigOptions(result.configOptions);
      }
      setACPModelMessage('Model updated');
    } catch (err) {
      console.error('Failed to update ACP model:', err);
      setACPModelMessage(
        err instanceof Error
          ? formatACPModelUpdateError(err.message, acpAgentModelOptions, selectedACPModel)
          : 'Failed to update model'
      );
    } finally {
      setIsSettingACPModel(false);
    }
  }, [
    sessionId,
    setACPConfigOption,
    acpModelConfigIdForUpdate,
    selectedACPModel,
    acpCurrentModelValue,
    acpAgentModelOptions,
    applyACPConfigOptions,
  ]);

  const handleSetACPEffort = useCallback(async () => {
    if (!sessionId || !acpEffortConfigId || !selectedACPEffort) return;
    if (selectedACPEffort === acpCurrentEffortValue) return;

    setIsSettingACPEffort(true);
    setACPEffortMessage(null);
    try {
      const result = await setACPConfigOption(acpEffortConfigId, selectedACPEffort);

      if (result?.configOptions) applyACPConfigOptions(result.configOptions);
      setACPEffortMessage('Effort updated');
    } catch (err) {
      console.error('Failed to update ACP effort:', err);
      setACPEffortMessage(err instanceof Error ? err.message : 'Failed to update effort');
    } finally {
      setIsSettingACPEffort(false);
    }
  }, [
    sessionId,
    setACPConfigOption,
    acpEffortConfigId,
    selectedACPEffort,
    acpCurrentEffortValue,
    applyACPConfigOptions,
  ]);

  const handleImageSelection = useCallback(async (files: FileList | File[] | null) => {
    if (!files) return;
    const selected = Array.from(files).filter(file => file.type.startsWith('image/'));
    const encoded = await Promise.all(selected.map(file => new Promise<{
      name: string;
      mimeType: string;
      data: string;
    }>((resolve, reject) => {
      const reader = new FileReader();
      reader.onerror = () => reject(reader.error ?? new Error(`Failed to read ${file.name}`));
      reader.onload = () => {
        const result = String(reader.result ?? '');
        resolve({
          name: file.name,
          mimeType: file.type,
          data: result.split(',', 2)[1] ?? '',
        });
      };
      reader.readAsDataURL(file);
    })));
    setAttachedImages(prev => [...prev, ...encoded].slice(0, 4));
    if (imageInputRef.current) imageInputRef.current.value = '';
  }, []);

  const handleImagePaste = useCallback((event: ClipboardEvent<HTMLTextAreaElement>) => {
    const images = Array.from(event.clipboardData.items)
      .filter(item => item.kind === 'file' && item.type.startsWith('image/'))
      .map(item => item.getAsFile())
      .filter((file): file is File => file !== null);
    if (images.length === 0) return;

    event.preventDefault();
    void handleImageSelection(images);
  }, [handleImageSelection]);

  const scrollToBottom = () => {
    messagesEndRef.current?.scrollIntoView({ behavior: 'smooth' });
  };

  const checkIfAtBottom = () => {
    if (!messagesContainerRef.current) return false;
    const container = messagesContainerRef.current;
    const threshold = 100; // 100px以内なら「下部にいる」と判断
    return container.scrollHeight - container.scrollTop - container.clientHeight <= threshold;
  };

  const handleScroll = useCallback(() => {
    if (!messagesContainerRef.current) return;

    const isAtBottom = checkIfAtBottom();
    setShouldAutoScroll(isAtBottom);

    // 下部にスクロールしたら新着メッセージ通知をクリア
    if (isAtBottom) {
      setHasNewMessages(false);
    }
  }, []);

  const loadMoreMessages = useCallback(async () => {
    if (!hasMoreMessages || isLoadingMore || !sessionId || !agentAPIRef.current) return;

    // Prevent loading if less than 2 seconds have passed since last load
    const now = Date.now();
    const timeSinceLastLoad = now - lastLoadTimeRef.current;
    const cooldownPeriod = 2000; // 2 seconds

    if (timeSinceLastLoad < cooldownPeriod) {
      console.log(`[loadMoreMessages] Cooldown active. Wait ${Math.ceil((cooldownPeriod - timeSinceLastLoad) / 1000)}s before loading more.`);
      return;
    }

    const container = messagesContainerRef.current;
    if (!container) return;

    // Update last load time
    lastLoadTimeRef.current = now;

    // Save current scroll position
    const previousScrollHeight = container.scrollHeight;
    const previousScrollTop = container.scrollTop;

    setIsLoadingMore(true);
    try {
      // Get the oldest message ID (smallest ID)
      const oldestMessage = messages[0];
      if (!oldestMessage || typeof oldestMessage.id !== 'number') {
        console.error('Invalid oldest message:', oldestMessage);
        setIsLoadingMore(false);
        setHasMoreMessages(false);
        return;
      }

      console.log('[loadMoreMessages] Fetching messages before ID:', oldestMessage.id);

      // Fetch messages before the oldest message ID using cursor-based pagination
      const response = await agentAPIRef.current.getSessionMessages(sessionId, {
        before: oldestMessage.id,
        limit: 50
      });

      if (!isValidSessionMessageResponse(response)) {
        console.warn('Invalid session messages response:', response);
        setIsLoadingMore(false);
        return;
      }

      const olderMessages = response?.messages || [];
      console.log(`[loadMoreMessages] Fetched ${olderMessages.length} older messages`);

      if (olderMessages.length > 0) {
        // Prepend older messages to the beginning
        setMessages(prev => [...olderMessages, ...prev]);

        // Use hasMore field from response to determine if there are more messages
        const hasMore = response?.hasMore ?? (olderMessages.length >= 50);
        setHasMoreMessages(hasMore);

        // Restore scroll position after DOM update
        setTimeout(() => {
          if (container) {
            const newScrollHeight = container.scrollHeight;
            const scrollDiff = newScrollHeight - previousScrollHeight;
            container.scrollTop = previousScrollTop + scrollDiff;
            console.log('[loadMoreMessages] Restored scroll position, scrollDiff:', scrollDiff);
          }
        }, 0);
      } else {
        console.log('[loadMoreMessages] No more older messages');
        setHasMoreMessages(false);
      }
    } catch (err) {
      console.error('Failed to load more messages:', err);
    } finally {
      setIsLoadingMore(false);
    }
  }, [hasMoreMessages, isLoadingMore, sessionId, messages]);

  // ESCキーでモーダルを閉じる
  useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        if (showTemplateModal) {
          setShowTemplateModal(false)
        } else if (showPRLinks) {
          setShowPRLinks(false)
        } else if (showFontSettings) {
          setShowFontSettings(false)
        } else if (showComposerMenu) {
          setShowComposerMenu(false)
        }
      }
    }

    if (showTemplateModal || showPRLinks || showFontSettings || showComposerMenu) {
      document.addEventListener('keydown', handleKeyDown)
    }

    return () => {
      document.removeEventListener('keydown', handleKeyDown)
    }
  }, [showTemplateModal, showPRLinks, showFontSettings, showComposerMenu])

  // Listen for font settings changes
  useEffect(() => {
    const handleFontSettingsChange = (event: Event) => {
      const customEvent = event as CustomEvent<FontSettings>
      if (customEvent.detail) {
        setFontSettings(customEvent.detail)
      }
    }

    window.addEventListener('fontSettingsChanged', handleFontSettingsChange)

    return () => {
      window.removeEventListener('fontSettingsChanged', handleFontSettingsChange)
    }
  }, []);

  // IntersectionObserver for infinite scroll (load more on scroll up)
  // Only activate after initial load is complete to prevent premature loading
  // Disabled while loading to prevent multiple simultaneous requests
  useEffect(() => {
    const topElement = messagesTopRef.current;

    // Don't observe if:
    // - Element doesn't exist
    // - No more messages to load
    // - Initial load not complete
    // - Currently loading (prevents rapid multiple requests)
    if (!topElement || !hasMoreMessages || !isInitialLoadComplete || isLoadingMore) {
      console.log('[IntersectionObserver] Skip setup:', {
        hasElement: !!topElement,
        hasMoreMessages,
        isInitialLoadComplete,
        isLoadingMore
      });
      return;
    }

    console.log('[IntersectionObserver] Setting up observer');

    const observer = new IntersectionObserver(
      (entries) => {
        console.log('[IntersectionObserver] Callback triggered:', {
          isIntersecting: entries[0].isIntersecting,
          hasMoreMessages
        });
        // Only trigger if the top element is visible
        if (entries[0].isIntersecting) {
          console.log('[IntersectionObserver] Loading more messages...');
          loadMoreMessages();
        }
      },
      { threshold: 0.1, root: messagesContainerRef.current }
    );

    observer.observe(topElement);

    return () => {
      console.log('[IntersectionObserver] Disconnecting observer');
      observer.disconnect();
    };
  }, [hasMoreMessages, isLoadingMore, loadMoreMessages, isInitialLoadComplete]);


  const loadTemplates = useCallback(async () => {
    try {
      const allTemplates = await messageTemplateManager.getTemplates();
      setTemplates(allTemplates);
    } catch (error) {
      console.error('Failed to load templates:', error);
      setTemplates([]);
    }
  }, []);

  const loadRecentMessages = useCallback(async () => {
    try {
      const messages = await recentMessagesManager.getRecentMessages();
      setRecentMessages(messages.map(msg => msg.content));
    } catch (error) {
      console.error('Failed to load recent messages:', error);
    }
  }, []);

  useEffect(() => {
    // Defer template and recent message loading to improve initial render speed
    const timeoutId = setTimeout(() => {
      loadTemplates();
      loadRecentMessages();
    }, 100);
    return () => clearTimeout(timeoutId);
  }, [loadRecentMessages, loadTemplates]);

  // Session-based polling for messages (optimized interval)
  const pollMessages = useCallback(async () => {
    if (!isConnected || !sessionId || !agentAPIRef.current) return;

    try {
      // Get the latest message ID for polling new messages only (claude agent only)
      const latestMessage = messages[messages.length - 1];
      const latestMessageId = latestMessage && typeof latestMessage.id === 'number' ? latestMessage.id : undefined;

      // Poll messages, status, pending actions, and session annotations.
      // For claude agents: fetch only new messages using 'after' parameter
      // For other agents: always fetch all messages to ensure timeline is updated
      const shouldRefreshAnnotations = Date.now() - lastSessionAnnotationLoadTimeRef.current > 5000;
      const [sessionMessagesResponse, sessionStatus, pendingActions, sessionListResponse] = await Promise.all([
        agentAPIRef.current.getSessionMessages(sessionId,
          agentType === 'claude' && latestMessageId !== undefined ? {
            after: latestMessageId, // Get messages with ID > latestMessageId (newer messages)
            limit: 50
          } : {
            limit: 50,
            direction: 'tail' // Get latest 50 messages
          }
        ),
        agentAPIRef.current.getSessionStatus(sessionId),
        agentAPIRef.current.getPendingActions(sessionId),
        shouldRefreshAnnotations ? agentAPIRef.current.search({ limit: 100 }) : Promise.resolve(null)
      ]);

      // Validate and safely handle session messages response
      if (!isValidSessionMessageResponse(sessionMessagesResponse)) {
        console.warn('Invalid session messages response structure during polling:', sessionMessagesResponse);
        return;
      }

      // Use SessionMessage directly for display
      const newMessages = sessionMessagesResponse?.messages || [];

      // Handle message updates based on agent type
      if (newMessages.length > 0) {
        if (agentType === 'claude') {
          // For claude agents: filter and append only truly new messages
          setMessages(prevMessages => {
            const existingIds = new Set(prevMessages.map(m => m.id));
            const trulyNewMessages = newMessages.filter(m => !existingIds.has(m.id));

            if (trulyNewMessages.length === 0) return prevMessages;

            return [...prevMessages, ...trulyNewMessages];
          });
        } else {
          // For other agents: always update with all messages to reflect timeline changes
          setMessages(prevMessages => mergeRefreshedMessageHistory(prevMessages, newMessages));
        }
      }

      const questionAction = pendingActions.find(action => action.type === 'answer_question' && action.content?.questions?.length);
      setPendingQuestion(questionAction ? { sessionId, action: questionAction } : null);

      const normalizedSessionStatus = { ...sessionStatus, status: normalizeAgentStatus(sessionStatus.status) };
      setAgentStatus(normalizedSessionStatus);
      if (sessionListResponse) {
        const session = getSessionFromList(sessionListResponse.sessions, sessionId);
        setSessionAnnotations(session?.annotations);
        setSessionModelOptions(session?.model_options ?? []);
        lastSessionAnnotationLoadTimeRef.current = Date.now();
      }
      // When the provisioner has permanently failed, surface the error once.
      if (
        sessionStatus.status === 'error' &&
        prevAgentStatusRef.current?.status !== 'error'
      ) {
        if (sessionStatus.error_code === 'codex_auth_required') {
          setError('Codex の認証期限が切れています。再認証してください。');
        } else {
          const detail = sessionStatus.message || '不明なエラー';
          setError(`セッションの起動に失敗しました: ${detail}`);
        }
      }
      prevAgentStatusRef.current = normalizedSessionStatus;
    } catch (err) {
      console.error('Failed to poll session data:', err);
      if (err instanceof AgentAPIProxyError) {
        if (err.status === 502 || err.status === 503) {
          // サービス一時停止の可能性があるため、エラーを表示せず継続
          console.warn('Received 502/503 during polling, continuing...');
        } else {
          setError(`Failed to update messages: ${err.message}`);
        }
      }
    }
  }, [isConnected, sessionId, messages, agentType]); // agentAPIを依存配列から除去

  async function submitQuestion(id: string, answers: Record<string, string | string[]>) {
    if (!agentAPIRef.current) throw new Error('Agent API unavailable');
    await agentAPIRef.current.sendAction(id, { type: 'answer_question', answers });
  }

  async function submitPermission(id: string, rpcId: number, optionId: string) {
    if (acpServerEnabled && acpServerClientRef.current) {
      await acpServerClientRef.current.sendPermissionResponse(id, rpcId, optionId);
    } else if (agentAPIRef.current) {
      await agentAPIRef.current.replyToACPPermission(id, rpcId, optionId);
    } else {
      throw new Error('ACP connection unavailable');
    }
    setPermissionState(previous => previous?.sessionId === id
      ? { sessionId: id, requests: previous.requests.filter(request => request.rpcId !== rpcId) }
      : previous);
  }

  // 1秒インターバルポーリング（初期化済みの非ACPセッションのみ動作）
  const pollingControl = useBackgroundAwareInterval(pollMessages, 1000, false);

  useEffect(() => {
    // Transport detection and initial history can take several seconds through
    // an external-session-manager tunnel. Starting the legacy poll before they
    // finish duplicates messages/status/action requests and makes those critical
    // bootstrap requests compete for the same tunnel.
    if (isConnected && isInitialLoadComplete && sessionId && !acpInfo) {
      pollingControl.start();
    } else {
      pollingControl.stop();
    }
    return () => pollingControl.stop();
  }, [isConnected, isInitialLoadComplete, sessionId, acpInfo, pollingControl]);

  // ACP EventSource cleanup on unmount / session change.
  useEffect(() => {
    return () => {
      if (acpEventSourceRef.current) {
        acpEventSourceRef.current.close();
        acpEventSourceRef.current = null;
      }
      if (acpStatusEventSourceRef.current) {
        acpStatusEventSourceRef.current.close();
        acpStatusEventSourceRef.current = null;
      }
    };
  }, [sessionId]);

  const activeACPSessionId = acpInfo?.sessionId;

  // Page visibility tracking for ACP reconnection.
  const isPageVisible = usePageVisibility();
  const prevIsPageVisibleRef = useRef<boolean>(true);

  // When the page transitions from hidden → visible with an active ACP session,
  // refresh the message history and reconnect the SSE stream if needed.
  useEffect(() => {
    const wasHidden = !prevIsPageVisibleRef.current;
    prevIsPageVisibleRef.current = isPageVisible;

    // Only act on hidden → visible transitions
    if (!isPageVisible || !wasHidden) return;
    if (activeACPSessionId === undefined || !sessionId || !agentAPIRef.current || acpInfo?.protocolVersion === 2) return;

    const reconnectACP = async () => {
      console.log('[ACP] Page became visible, refreshing messages and checking SSE connection...');

      // 1. Fetch fresh message history from the bridge
      try {
        const latestResult = await agentAPIRef.current!.getACPMessageHistory(sessionId, activeACPSessionId);
        const rewindCursor = latestResult.lastSuccessfulRewindCursorId;
        if (rewindCursor && (lastRewindRef.current?.sessionId !== sessionId || lastRewindRef.current.cursorId !== rewindCursor)) {
          refreshAfterRewind(rewindCursor);
          return;
        }
        const latestPromptIndex = latestResult.userPromptIndex ?? getLatestACPUserPromptIndex(latestResult.userPrompts);
        const currentStartIndex = loadedACPStartPromptIndexRef.current;

        if (latestPromptIndex !== null && canRebuildCompleteHistoryWindow(currentStartIndex, latestPromptIndex)) {
          const historicalTurns = await Promise.all(
            Array.from({ length: latestPromptIndex - currentStartIndex }, (_, offset) => {
              const promptIndex = currentStartIndex + offset;
              return agentAPIRef.current!.getACPMessageHistory(sessionId, activeACPSessionId, promptIndex)
                .then(result => withACPHistoryMessageIds(result.messages, promptIndex));
            })
          );
          const refreshedMessages = [...historicalTurns.flat(), ...latestResult.messages];
          // Every loaded turn was rebuilt above, including the common case where
          // only the latest turn is loaded. Replace this complete window instead
          // of merging by local ID: bridge history can assign different IDs from
          // the live SSE stream (and from an earlier refresh), so merging retains
          // another copy each time the page becomes visible.
          setMessages(currentMessages => replaceRebuiltMessageHistory(currentMessages, refreshedMessages));
          setLoadedACPStartPromptIndex(currentStartIndex);
        } else {
          setMessages(currentMessages => mergeRefreshedMessageHistory(currentMessages, latestResult.messages));
          setLoadedACPStartPromptIndex(latestPromptIndex);
        }
        setACPUserPrompts(latestResult.userPrompts);
        console.log(`[ACP] Refreshed messages after visibility change`);
      } catch (err) {
        console.warn('[ACP] Failed to refresh message history on visibility change:', err);
      }

      // 2. Fetch current agent status
      try {
        if (!forkId) {
          const currentStatus = await agentAPIRef.current!.getSessionStatus(sessionId);
          setAgentStatus({ ...currentStatus, status: normalizeAgentStatus(currentStatus.status) });
        }
      } catch {
        // Non-fatal — status will be updated via SSE events
      }

      // 3. Reconnect SSE
      console.log('[ACP] Reconnecting SSE after visibility change...');
      if (acpEventSourceRef.current) {
        acpEventSourceRef.current.close();
      }
      setMessageSSEConnectionStatus('connecting');

      const reconnectCallbacks = {
          onRewind: refreshAfterRewind,
          onCursorUpdate: refreshACPCursors,
          onMessage: (msg: SessionMessage) => {
            setMessages(prev => [...prev, msg]);
          },
          onChunk: (msgId: number, text: string) => {
            setMessages(prev => prev.map(m =>
              m.id === msgId ? { ...m, content: m.content + text } : m
            ));
          },
          onImageChunk: (msgId: number, image: { mimeType: string; data: string }) => {
            setMessages(prev => prev.map(m =>
              m.id === msgId ? { ...m, images: [...(m.images ?? []), image] } : m
            ));
          },
          onThoughtChunk: (msgId: number, thought: string) => {
            setMessages(prev => prev.map(m =>
              m.id === msgId ? { ...m, thought: (m.thought ?? '') + thought } : m
            ));
          },
          onToolUpdate: (toolCallId: string, status: string) => {
            setMessages(prev => prev.map(m =>
              m.toolUseId === toolCallId
                ? { ...m, content: JSON.stringify({ ...JSON.parse(m.content || '{}'), _status: status }) }
                : m
            ));
          },
          onToolInputUpdate: (toolCallId: string, input: unknown, title?: string, locations?: Array<{ path: string; line?: number }>) => {
            setMessages(prev => prev.map(m => {
              if (m.toolUseId !== toolCallId) return m;
              try {
                const toolObj = JSON.parse(m.content || '{}');
                return { ...m, content: JSON.stringify({
                  ...toolObj,
                  input,
                  ...(title != null ? { title } : {}),
                  ...(locations != null ? { locations } : {}),
                })};
              } catch { return m; }
            }));
          },
          onModeUpdate: (modeId: string) => {
            console.log('[ACP] current_mode_update:', modeId);
          },
          onConfigOptionsUpdate: (configOptions: ACPConfigOption[]) => {
            applyACPConfigOptions(configOptions);
          },
          onElicitationState: (requests: ACPElicitation[]) => setElicitationState({ sessionId, requests }),
          onPermissionState: (requests: ACPPermission[]) => setPermissionState({ sessionId, requests }),
          onPermission: (action: PendingAction, rpcId: number, owner?: string) => receivePermission(sessionId, { action, rpcId, sessionId: owner }),
          onConnectionOpen: () => {
            setMessageSSEConnectionStatus('connected');
            refreshACPCursors();
          },
          onConnectionConnecting: () => {
            setMessageSSEConnectionStatus('connecting');
          },
          onConnectionClosed: () => {
            setMessageSSEConnectionStatus('connecting');
          },
          onError: (err: Event | Error) => {
            console.error('[ACP] SSE error callback (from visibility reconnect):', err);
          },
      };

      if (acpServerEnabled && acpServerClientRef.current) {
        acpEventSourceRef.current = acpServerClientRef.current.subscribeToEvents(
          sessionId,
          reconnectCallbacks
        );
      } else {
        acpEventSourceRef.current = agentAPIRef.current!.subscribeToACPSessionEvents(
          sessionId,
          activeACPSessionId,
          {
            ...reconnectCallbacks,
            onCommandsUpdate: (commands) => {
              console.log('[ACP] available_commands_update:', commands);
            },
          }
        );
      }
      console.log('[ACP] SSE reconnected after visibility change');
    };

    reconnectACP();
  }, [isPageVisible, activeACPSessionId, acpInfo?.protocolVersion, sessionId, acpServerEnabled, applyACPConfigOptions, receivePermission, refreshACPCursors, forkId, refreshAfterRewind]);

  // Handle new messages and auto-scroll
  useEffect(() => {
    const currentLength = messages.length;
    const previousLength = prevMessagesLengthRef.current;
    
    // 新しいメッセージが追加された場合
    if (currentLength > previousLength) {
      if (shouldAutoScroll) {
        // ユーザーが下部にいる場合のみ自動スクロール
        scrollToBottom();
      } else {
        // ユーザーが上部を見ている場合は新着通知を表示
        setHasNewMessages(true);
      }
    }
    
    prevMessagesLengthRef.current = currentLength;
  }, [messages, shouldAutoScroll]);

  const sendMessage = useCallback(async (messageType: 'user' | 'raw' = 'user', content?: string) => {
    const messageContent = content || inputValue.trim();
    
    if (!messageContent && attachedImages.length === 0 && messageType === 'user') return;
    if (isLoading || !isConnected || (forkId && !acpInfo?.sessionId)) return;
    
    if (foregroundRunning && messageType === 'user') {
      setError('Agent is currently running. Please wait for it to become stable.');
      return;
    }

    setIsLoading(true);
    setError(null);

    try {
      if (sessionId) {
        // Send message via session
        if (!agentAPIRef.current) {
          setError('AgentAPI client not available');
          return;
        }

        if (acpInfo) {
          // ── ACP session: send prompt ──────────────────────────────────────
          const promptId = acpNextPromptId.current++;
          // Do NOT add the user message locally here.
          // The bridge broadcasts a synthetic user_message_chunk via SSE,
          // which will arrive via onMessage and be added to the message list.
          const prompt = [
            ...(messageContent ? [{ type: 'text' as const, text: messageContent }] : []),
            ...attachedImages.map(image => ({
              type: 'image' as const,
              mimeType: image.mimeType,
              data: image.data,
            })),
          ];
          if (acpServerEnabled && acpServerClientRef.current) {
            // ACP server mode: global POST /acp endpoint with proxy session ID
            await acpServerClientRef.current.sendPrompt(sessionId!, prompt, promptId);
          } else {
            // Per-session bridge mode: POST /{proxySessionId}/rpc directly to the bridge.
            // acpInfo.sessionId is the bridge-internal ACP session ID.
            await agentAPIRef.current.sendACPPrompt(sessionId!, acpInfo.sessionId, prompt, promptId);
          }
        } else if (acpServerEnabled && acpServerClientRef.current) {
          // ── Global ACP server only (no per-session bridge) ────────────
          const promptId = acpNextPromptId.current++;
          const prompt = [
            ...(messageContent ? [{ type: 'text' as const, text: messageContent }] : []),
            ...attachedImages.map(image => ({
              type: 'image' as const,
              mimeType: image.mimeType,
              data: image.data,
            })),
          ];
          await acpServerClientRef.current.sendPrompt(sessionId, prompt, promptId);
        } else {
          // ── Regular session ───────────────────────────────────────────
          const sessionMessage = await agentAPIRef.current.sendSessionMessage(sessionId, {
            content: messageContent,
            type: messageType
          });

          // For user messages, add to messages
          if (messageType === 'user') {
            setMessages(prev => [...prev, sessionMessage]);
          }
        }
      } else {
        setError('No session ID available. Cannot send message.');
        return;
      }

      if (messageType === 'user') {
        // 最近のメッセージに保存
        await recentMessagesManager.saveMessage(messageContent);
        await loadRecentMessages();

        setInputValue('');
        setAttachedImages([]);
        // メッセージ送信時は必ずスクロール
        setShouldAutoScroll(true);
        setTimeout(() => scrollToBottom(), 100);
      }
    } catch (err) {
      console.error('Failed to send message:', err);
      // Reset status to stable if the send failed so the UI doesn't get stuck at 'running'
      setAgentStatus(prev => prev?.status === 'running' ? { status: 'stable' } : prev);
      if (err instanceof AgentAPIProxyError) {
        // Handle timeout errors specially
        if (err.code === 'TIMEOUT_ERROR') {
          setError(`${err.message}`);
        } else {
          setError(`メッセージ送信に失敗しました: ${err.message} (セッション: ${sessionId})`);
        }
      } else {
        setError(`メッセージ送信に失敗しました: ${err instanceof Error ? err.message : '不明なエラー'}`);
      }
    } finally {
      setIsLoading(false);
    }
  }, [inputValue, attachedImages, isLoading, isConnected, sessionId, foregroundRunning, loadRecentMessages, acpInfo, acpServerEnabled, forkId]);

  const sendComposerMessage = useCallback(async () => {
    if (!selectedHerdrTerminal) {
      await sendMessage();
      return;
    }
    const content = inputValue.trim();
    if (!content || !sessionId || !agentAPIRef.current || isHerdrActionPending || !isConnected) return;

    setIsHerdrActionPending(true);
    setError(null);
    try {
      await agentAPIRef.current.sendHerdrTerminal(sessionId, selectedHerdrTerminal, content);
      setInputValue('');
      setHerdrRefreshToken(current => current + 1);
    } catch (err) {
      setError(`Herdr エージェントへの送信に失敗しました: ${err instanceof Error ? err.message : '不明なエラー'}`);
    } finally {
      setIsHerdrActionPending(false);
    }
  }, [inputValue, isConnected, isHerdrActionPending, selectedHerdrTerminal, sendMessage, sessionId]);

  const interruptSelectedHerdr = useCallback(async () => {
    if (!selectedHerdrTerminal || !sessionId || !agentAPIRef.current || isHerdrActionPending) return;
    setIsHerdrActionPending(true);
    setError(null);
    try {
      await agentAPIRef.current.interruptHerdrTerminal(sessionId, selectedHerdrTerminal);
      setHerdrRefreshToken(current => current + 1);
    } catch (err) {
      setError(`Herdr エージェントを中断できませんでした: ${err instanceof Error ? err.message : '不明なエラー'}`);
    } finally {
      setIsHerdrActionPending(false);
    }
  }, [isHerdrActionPending, selectedHerdrTerminal, sessionId]);

  const sendStopSignal = async () => {
    if (!sessionId || !agentAPIRef.current || (forkId && !acpInfo?.sessionId)) {
      setError('セッションが利用できません');
      return;
    }

    try {
      if (acpInfo) {
        // ACP セッション: cancel
        if (acpServerEnabled && acpServerClientRef.current) {
          // ACP server mode: global POST /acp endpoint
          await acpServerClientRef.current.cancelSession(sessionId);
          console.log('Stop signal sent via ACP session/cancel (global ACP server)');
        } else {
          // Per-session bridge mode: POST /{proxySessionId}/rpc directly
          await agentAPIRef.current.cancelACPSession(sessionId, acpInfo.sessionId);
          console.log('Stop signal sent via ACP session/cancel (per-session bridge)');
        }
      } else if (acpServerEnabled && acpServerClientRef.current) {
        // グローバル ACP サーバーモード (per-session bridge なし): ACP cancel を使用
        await acpServerClientRef.current.cancelSession(sessionId);
        console.log('Stop signal sent via ACP session/cancel (global ACP server)');
      } else if (agentType === 'claude' || agentType === 'codex') {
        // agentapi ベースのエージェント（claude, codex）: /action エンドポイントを使用
        await agentAPIRef.current.sendAction(sessionId, { type: 'stop_agent' });
        console.log('Stop signal sent via /action endpoint (agent type:', agentType, ')');
      } else {
        // デフォルト・素のシェルセッション: Ctrl+C を送信
        await agentAPIRef.current.sendSessionMessage(sessionId, {
          content: '\x03', // Ctrl+C
          type: 'raw'
        });
        console.log('Stop signal sent via Ctrl+C (raw message)');
      }
    } catch (err) {
      console.error('Failed to send stop signal:', err);
      setError('停止シグナルの送信に失敗しました');
    }
  };

  const sendArrowUp = () => {
    // Send up arrow key (raw message)
    sendMessage('raw', '\u001b[A');
  };

  const registerOneTimeSecret = async () => {
    if (!sessionId || !agentAPIRef.current || !secretValue) return;
    setIsRegisteringSecret(true);
    setSecretFeedback(null);
    try {
      await agentAPIRef.current.createSessionSecret(sessionId, secretValue, secretLifetime);
      setSecretValue('');
      setShowSecretModal(false);
      setSecretFeedback('秘匿情報を登録しました。取得後は明示的に再取得を許可できます。');
    } catch (err) {
      setError(`秘匿情報の登録に失敗しました: ${err instanceof Error ? err.message : '不明なエラー'}`);
    } finally {
      setIsRegisteringSecret(false);
    }
  };

  const loadSessionSecrets = async () => {
    if (!sessionId || !agentAPIRef.current) return;
    setIsLoadingSessionSecrets(true);
    try {
      const response = await agentAPIRef.current.listSessionSecrets(sessionId);
      setSessionSecrets(response.secrets || []);
    } catch (err) {
      setError(`秘匿情報の状態取得に失敗しました: ${err instanceof Error ? err.message : '不明なエラー'}`);
    } finally {
      setIsLoadingSessionSecrets(false);
    }
  };

  const closeSecretModal = () => {
    if (isRegisteringSecret) return;
    setSecretValue('');
    setShowSecretModal(false);
  };

  const reauthorizeOneTimeSecret = async (secretId: string) => {
    if (!sessionId || !agentAPIRef.current) return;
    setIsRegisteringSecret(true);
    setSecretFeedback(null);
    try {
      await agentAPIRef.current.reauthorizeSessionSecret(sessionId, secretId, secretLifetime);
      setShowSecretModal(false);
      setSecretFeedback('同じ秘匿情報の再取得を1回許可しました。');
    } catch (err) {
      setError(`再取得の許可に失敗しました: ${err instanceof Error ? err.message : '不明なエラー'}`);
    } finally {
      setIsRegisteringSecret(false);
    }
  };

  const sendArrowDown = () => {
    // Send down arrow key (raw message)
    sendMessage('raw', '\u001b[B');
  };

  const sendEnterKey = () => {
    // Send enter key (raw message)
    sendMessage('raw', '\r');
  };


  const deleteSession = useCallback(async () => {
    if (!sessionId) return;
    
    const confirmed = window.confirm('このセッションを削除しますか？この操作は元に戻せません。');
    if (!confirmed) return;

    setIsDeleting(true);
    setError(null);

    try {
      if (!agentAPIRef.current) {
        setError('AgentAPI client not available');
        return;
      }
      await agentAPIRef.current.delete(sessionId);
      // セッション削除後、conversation画面にリダイレクト
      router.push('/chats');
    } catch (err) {
      console.error('Failed to delete session:', err);
      if (err instanceof AgentAPIProxyError) {
        setError(`セッションの削除に失敗しました: ${err.message}`);
      } else {
        setError('セッションの削除に失敗しました');
      }
    } finally {
      setIsDeleting(false);
    }
  }, [sessionId, router]);

  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'Enter') {
      const enterKeyBehavior = getEnterKeyBehavior();
      // 'send' モード: Enter で送信、Cmd/Ctrl+Enter で改行
      // 'newline' モード: Enter で改行、Cmd/Ctrl+Enter で送信
      const isModifierKeyPressed = e.metaKey || e.ctrlKey;
      const shouldSend = enterKeyBehavior === 'send' ? !isModifierKeyPressed : isModifierKeyPressed;

      if (shouldSend) {
        e.preventDefault();
        void sendComposerMessage();
      }
    }
  };

  const handleFontSizeChange = (newSize: number) => {
    const newSettings = { ...fontSettings, fontSize: newSize };
    saveFontSettings(newSettings);  // Save to localStorage and trigger event
  };

  const handleFontFamilyChange = (newFamily: FontFamily) => {
    const newSettings = { ...fontSettings, fontFamily: newFamily };
    saveFontSettings(newSettings);  // Save to localStorage and trigger event
  };

  const formatTimestamp = useCallback((timestamp: string) => {
    return new Date(timestamp).toLocaleTimeString();
  }, []);

  return (
    <div className="flex flex-col h-full bg-white dark:bg-gray-900" style={{ position: 'relative', minHeight: 0 }}>
      {/* ── Unified full-width header ── */}
      <div className="bg-white dark:bg-gray-900 border-b border-gray-200 dark:border-gray-700 px-3 sm:px-4 py-1.5 sm:py-2 flex-shrink-0">
        <div className="flex items-center justify-between">
          <div className="flex items-center space-x-1 sm:space-x-2">
            {/* Sidebar toggle */}
            <button
              onClick={toggleSidebar}
              className="hidden md:flex items-center justify-center p-1.5 text-gray-400 hover:text-gray-600 dark:text-gray-500 dark:hover:text-gray-300 hover:bg-gray-100 dark:hover:bg-gray-800 rounded-md transition-colors"
              title={sidebarVisible ? 'セッション一覧を隠す' : 'セッション一覧を表示'}
            >
              <svg className="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M4 6h16M4 12h16M4 18h16" />
              </svg>
            </button>
            <SessionChatHeading sessionId={sessionId} />
          </div>
          <div className="flex items-center space-x-2 sm:space-x-4">
            {/* Agent Status */}
            {agentStatus && (
              <div
                className="flex items-center justify-center p-1"
                role="status"
                aria-label={agentStatus.status === 'stable' ? 'エージェント利用可能' : agentStatus.status === 'running' ? 'エージェント進行中' : `エージェント: ${agentStatus.status}`}
                title={agentStatus.status === 'stable' ? 'エージェント利用可能' : agentStatus.status === 'running' ? 'エージェント進行中' : `エージェント: ${agentStatus.status}`}
              >
                <div className={`h-2.5 w-2.5 rounded-full ${agentStatus.status === 'stable' ? 'bg-green-500' : 'bg-yellow-500'} ${agentStatus.status === 'running' ? 'animate-pulse' : ''}`}></div>
              </div>
            )}


            {foreground && (
              <span role="status" aria-label="Foreground work">
                {foreground.state === 'idle' ? (
                  foreground.stopReason === 'error' ? 'Turn failed' :
                    foreground.stopReason === 'cancelled' ? 'Turn cancelled' : 'Foreground idle'
                ) : foreground.state === 'running' ? 'Foreground running' :
                  foreground.state === 'requires_action' ? 'Waiting for action' :
                    foreground.state === 'suspended' ? 'Session suspended' : 'Foreground unconfirmed'}
              </span>
            )}

            {/* Stop Button */}
            {canStopForeground && (
              <button
                onClick={sendStopSignal}
                disabled={!isConnected || isLoading}
                className="px-2 sm:px-3 py-1 bg-red-600 hover:bg-red-700 disabled:bg-gray-300 dark:disabled:bg-gray-600 text-white text-xs sm:text-sm rounded-md transition-colors disabled:cursor-not-allowed flex items-center space-x-1"
                title="Force Stop (ESC)"
              >
                <svg className="w-3 h-3 sm:w-4 sm:h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M21 12a9 9 0 11-18 0 9 9 0 0118 0z" />
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M9 10h6v4H9z" />
                </svg>
                <span className="hidden sm:inline">Stop</span>
              </button>
            )}
            
            {/* Connection Status */}
            <div className="flex items-center space-x-1 sm:space-x-2">
              <div className={`w-2 h-2 rounded-full ${connectionStatusDotClass}`}></div>
              <span className={`text-xs sm:text-sm ${connectionStatusTextClass} hidden sm:inline`}>
                {connectionStatusLabel}
              </span>
            </div>

            {/* Delete Session Button */}
            {sessionId && (
              <button
                onClick={deleteSession}
                disabled={isDeleting}
                className="p-2 text-red-500 hover:text-red-700 dark:text-red-400 dark:hover:text-red-200 hover:bg-red-50 dark:hover:bg-red-900/20 rounded-md transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
                title={isDeleting ? 'セッションを削除中...' : 'セッションを削除'}
              >
                {isDeleting ? (
                  <svg className="animate-spin w-5 h-5" fill="none" viewBox="0 0 24 24">
                    <circle className="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" strokeWidth="4"></circle>
                    <path className="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path>
                  </svg>
                ) : (
                  <svg className="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                    <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M19 7l-.867 12.142A2 2 0 0116.138 21H7.862a2 2 0 01-1.995-1.858L5 7m5 4v6m4-6v6m1-10V4a1 1 0 00-1-1h-4a1 1 0 00-1 1v3M4 7h16" />
                  </svg>
                )}
              </button>
            )}

            {/* Related Links Button - 必要なときだけ表示 */}
            {relatedLinks.length > 0 && (
              <button
                onClick={() => setShowPRLinks(!showPRLinks)}
                className="p-2 text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200 hover:bg-gray-100 dark:hover:bg-gray-800 rounded-md transition-colors relative"
                title={`関連リンク (${relatedLinks.length}件)`}
              >
                <svg className="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M13.5 6H15a3 3 0 010 6h-1.5m-3 0H9a3 3 0 010-6h1.5m-1 6h5" />
                </svg>
                <span className="absolute -top-1 -right-1 bg-gray-500 text-white text-xs rounded-full h-5 w-5 flex items-center justify-center">
                  {relatedLinks.length}
                </span>
              </button>
            )}


            {/* Share Session Button */}
            {sessionId && agentAPI && (
              <SandboxDomainsButton sessionId={sessionId} agentAPI={agentAPI} />
            )}

            {sessionId && agentAPI && (
              <ShareSessionButton sessionId={sessionId} agentAPI={agentAPI} />
            )}

            {/* Settings Navigation Button */}
            <button
              onClick={() => router.push('/settings')}
              className="p-2 text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200 hover:bg-gray-100 dark:hover:bg-gray-800 rounded-md transition-colors"
              title="Settings"
            >
              <svg className="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M10.325 4.317c.426-1.756 2.924-1.756 3.35 0a1.724 1.724 0 002.573 1.066c1.543-.94 3.31.826 2.37 2.37a1.724 1.724 0 001.065 2.572c1.756.426 1.756 2.924 0 3.35a1.724 1.724 0 00-1.066 2.573c.94 1.543-.826 3.31-2.37 2.37a1.724 1.724 0 00-2.572 1.065c-.426 1.756-2.924 1.756-3.35 0a1.724 1.724 0 00-2.573-1.066c-1.543.94-3.31-.826-2.37-2.37a1.724 1.724 0 00-1.065-2.572c-1.756-.426-1.756-2.924 0-3.35a1.724 1.724 0 001.066-2.573c-.94-1.543.826-3.31 2.37-2.37.996.608 2.296.07 2.572-1.065z" />
                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M15 12a3 3 0 11-6 0 3 3 0 016 0z" />
              </svg>
            </button>
          </div>
        </div>
        {error && (
          <div className="mt-4 p-3 bg-red-50 dark:bg-red-900/20 border border-red-200 dark:border-red-800 rounded-md text-red-700 dark:text-red-400 text-sm">
            {error}
            {error === 'Codex の認証期限が切れています。再認証してください。' && (
              <> <a href="/settings#codex-device-auth" className="font-medium underline">Codex を再認証</a></>
            )}
          </div>
        )}
        
      </div>

      {/* ── Body: sidebar + chat content ── */}
      <div className="flex-1 flex overflow-hidden min-h-0">

        {/* Session list sidebar (desktop only — hidden on mobile) */}
        {sessionId && (
          <div className="hidden md:flex">
            <SessionListSidebar
              currentSessionId={sessionId}
              isVisible={sidebarVisible}
            />
          </div>
        )}

        {/* Chat content column */}
        <div className="flex-1 flex flex-col min-w-0 min-h-0">

      {/* Messages */}
      <div
        ref={messagesContainerRef}
        onScroll={handleScroll}
        onTouchStart={handleMessagesTouchStart}
        onTouchMove={handleMessagesTouchMove}
        onTouchEnd={finishMessagesPull}
        onTouchCancel={finishMessagesPull}
        className="flex-1 overflow-y-auto bg-white dark:bg-gray-900 mobile-scroll min-h-0 relative"
        style={{ 
          overscrollBehavior: 'contain',
          WebkitOverflowScrolling: 'touch',
          transform: 'translateZ(0)' // GPU acceleration
        }}
      >
        {(acpPullDistance > 0 || isLoadingACPPromptHistory) && (
          <div
            className="pointer-events-none absolute inset-x-0 top-0 z-20 flex h-9 items-center justify-center border-b border-blue-100 bg-blue-50/95 text-xs text-blue-700 shadow-sm dark:border-blue-900/40 dark:bg-blue-950/80 dark:text-blue-200"
            style={{ transform: isLoadingACPPromptHistory ? 'translateY(0)' : `translateY(${Math.max(0, Math.min(acpPullDistance, 36)) - 36}px)` }}
          >
            {isLoadingACPPromptHistory ? (
              <span className="inline-flex items-center gap-2">
                <span className="h-3 w-3 animate-spin rounded-full border-2 border-blue-300 border-t-blue-700 dark:border-blue-700 dark:border-t-blue-200" />
                読み込み中...
              </span>
            ) : acpPullDistance >= acpPullThreshold ? (
              '離して読み込み'
            ) : (
              '前のターン'
            )}
          </div>
        )}

        {canLoadPreviousACPTurn() && (
          <div className="hidden justify-center border-b border-gray-100 bg-white px-4 py-3 md:flex dark:border-gray-800 dark:bg-gray-900">
            <button
              type="button"
              onClick={() => void loadPreviousACPTurn()}
              disabled={isLoadingACPPromptHistory}
              className="inline-flex items-center gap-2 rounded-full border border-blue-200 bg-white px-4 py-2 text-sm font-medium text-blue-700 shadow-sm transition-colors hover:bg-blue-50 disabled:cursor-not-allowed disabled:opacity-60 dark:border-blue-800 dark:bg-gray-900 dark:text-blue-200 dark:hover:bg-blue-950"
            >
              {isLoadingACPPromptHistory ? (
                <span className="h-4 w-4 animate-spin rounded-full border-2 border-blue-300 border-t-blue-700 dark:border-blue-700 dark:border-t-blue-200" />
              ) : (
                <svg className="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 19V5m0 0l-7 7m7-7l7 7" />
                </svg>
              )}
              {isLoadingACPPromptHistory ? '読み込み中...' : '前のターンを読み込む'}
            </button>
          </div>
        )}

        {agentStatus?.status === 'error' && !acpInfo?.sessionId && (
          <div className="flex flex-col items-center justify-center py-12 px-6">
            <div className="mb-4 text-red-500 dark:text-red-400">
              <svg className="w-14 h-14 mx-auto" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={1.5}
                  d="M12 9v3.75m-9.303 3.376c-.866 1.5.217 3.374 1.948 3.374h14.71c1.73 0 2.813-1.874 1.948-3.374L13.949 3.378c-.866-1.5-3.032-1.5-3.898 0L2.697 16.126zM12 15.75h.007v.008H12v-.008z" />
              </svg>
            </div>
            <p className="text-lg font-semibold text-red-600 dark:text-red-400">セッションの起動に失敗しました</p>
            {agentStatus.message && (
              <p className="mt-2 text-sm text-gray-600 dark:text-gray-400 max-w-lg text-center break-words">
                {agentStatus.message}
              </p>
            )}
            <p className="mt-4 text-xs text-gray-400 dark:text-gray-500">セッションを削除して再作成してください</p>
          </div>
        )}

        {!isInitialLoadComplete && agentStatus?.status !== 'error' && (
          <div className="mx-auto flex w-full max-w-3xl items-center gap-3 px-4 py-6 text-gray-500 dark:text-gray-400 sm:px-6">
            <div className="h-5 w-5 flex-none animate-spin rounded-full border-2 border-gray-200 border-t-blue-500 dark:border-gray-700 dark:border-t-blue-400" />
            <div className="min-w-0">
              <p className="text-sm font-medium text-gray-700 dark:text-gray-200">
                {isResuming ? 'セッションを再開しています' : 'チャットを準備しています'}
              </p>
              <p className="mt-0.5 text-xs text-gray-500 dark:text-gray-400">
                {isResuming
                  ? '保存された会話と実行環境を復元しています。準備ができると自動的に表示されます。'
                  : acpInfo ? 'メッセージ履歴を読み込んでいます' : 'セッションへの接続を待機しています'}
              </p>
            </div>
          </div>
        )}

        {isInitialLoadComplete && messages.length === 0 && isConnected && (
          <div className="text-center text-gray-500 dark:text-gray-400 py-12">
            <div className="mb-3">
              <svg className="w-12 h-12 mx-auto text-gray-300 dark:text-gray-600" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={1} d="M8 12h.01M12 12h.01M16 12h.01M21 12c0 4.418-4.03 8-9 8a9.863 9.863 0 01-4.255-.949L3 20l1.395-3.72C3.512 15.042 3 13.574 3 12c0-4.418 4.03-8 9-8s9 3.582 9 8z" />
              </svg>
            </div>
            <p className="text-lg font-medium">No conversation yet</p>
            <p className="text-sm mt-1">Start a conversation with the agent below</p>
          </div>
        )}

        {acpInfo?.sessionId && sessionId && (
          <ACPSubagentTree connected={isConnected} messages={messages} root={acpInfo.sessionId} onCancel={async childId => {
            if (acpServerEnabled && acpServerClientRef.current) {
              await acpServerClientRef.current.cancelSubagent(sessionId, childId);
            } else if (agentAPIRef.current) {
              await agentAPIRef.current.cancelACPSubagent(sessionId, childId);
            } else {
              throw new Error('ACP session unavailable');
            }
          }} />
        )}

        {/* Loading indicator for infinite scroll - at the top */}
        {isLoadingMore && (
          <div className="flex justify-center items-center py-4">
            <div className="animate-spin rounded-full h-6 w-6 border-b-2 border-blue-600"></div>
            <span className="ml-2 text-sm text-gray-600 dark:text-gray-400">読み込み中...</span>
          </div>
        )}

        {/* Intersection observer target for infinite scroll */}
        <div ref={messagesTopRef} style={{ height: '1px' }} />

        <div className="divide-y divide-gray-200 dark:divide-gray-700">
          {(() => {
            const renderedMessages: ReactElement[] = [];
            const processedIds = new Set<number>();

            timeline.forEach((message) => {
              if (message.subagent || message.displayTerminal || message.displayTerminalRefs) return;
              if (message.asyncTask) {
                const task = message.asyncTask;
                renderedMessages.push(
                  <ACPAsyncTaskCard
                    key={JSON.stringify([sessionId, task.workType, task.id])}
                    task={task}
                    timestamp={formatTimestamp(message.timestamp || message.time || '')}
                    onStop={sessionId && isConnected ? async () => {
                      if (acpServerEnabled && acpServerClientRef.current) {
                        await acpServerClientRef.current.stopAsyncTask(sessionId, task.id, task.workType);
                      } else if (agentAPIRef.current && acpInfo?.sessionId) {
                        await agentAPIRef.current.stopACPAsyncTask(sessionId, acpInfo.sessionId, task.id, task.workType);
                      } else {
                        throw new Error('ACP connection unavailable');
                      }
                    } : undefined}
                  />,
                );
                return;
              }
              // すでに処理済みのメッセージはスキップ
              if (processedIds.has(message.id)) return;

              // parentToolUseId を持つ tool_result は親の tool_use と一緒に表示されるのでスキップ
              if (message.role === 'tool_result' && message.parentToolUseId) {
                processedIds.add(message.id);
                return;
              }

              // tool_use の場合、対応する tool_result を探す
              if (message.role === 'agent' && message.toolUseId) {
                const toolResult = messages.find(m =>
                  m.role === 'tool_result' &&
                  m.parentToolUseId === message.toolUseId
                );

                if (toolResult) {
                  processedIds.add(toolResult.id);
                }

                renderedMessages.push(
                  <MessageItem
                    key={message.id}
                    message={message}
                    toolResult={toolResult}
                    displayTerminals={terminalsByTool.get(message.toolUseId)}
                    formatTimestamp={formatTimestamp}
                    fontSettings={fontSettings}
                    isClaudeAgent={agentType === 'claude' || agentType === 'codex' || isACPAgentType(agentType)}
                  />
                );
                processedIds.add(message.id);
                return;
              }

              // 通常のメッセージ (user, assistant, agent without toolUseId, standalone tool_result)
              if (
                message.role === 'user' ||
                message.role === 'assistant' ||
                message.role === 'agent' ||
                message.role === 'tool_result'
              ) {
                renderedMessages.push(
                  <MessageItem
                    key={message.id}
                    message={message}
                    formatTimestamp={formatTimestamp}
                    fontSettings={fontSettings}
                    isClaudeAgent={agentType === 'claude' || agentType === 'codex' || isACPAgentType(agentType)}
                  />
                );
                processedIds.add(message.id);
              }
            });

            return renderedMessages;
          })()}
        </div>
        <div ref={messagesEndRef} />
        
        {/* 新着メッセージ通知とスクロールボタン */}
        {hasNewMessages && (
          <div className="absolute bottom-4 left-1/2 transform -translate-x-1/2">
            <button
              onClick={() => {
                setShouldAutoScroll(true);
                setHasNewMessages(false);
                scrollToBottom();
              }}
              className="bg-blue-600 hover:bg-blue-700 text-white px-4 py-2 rounded-full shadow-lg flex items-center space-x-2 transition-colors"
            >
              <span className="text-sm">新しいメッセージ</span>
              <svg className="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M19 14l-7 7m0 0l-7-7m7 7V3" />
              </svg>
            </button>
          </div>
        )}
        
        {/* スクロールボタン（新着メッセージがない場合でも表示） */}
        {!shouldAutoScroll && !hasNewMessages && (
          <div className="absolute bottom-4 right-4">
            <button
              onClick={() => {
                setShouldAutoScroll(true);
                scrollToBottom();
              }}
              className="bg-gray-600 hover:bg-gray-700 text-white p-2 rounded-full shadow-lg transition-colors"
              title="最新メッセージにスクロール"
            >
              <svg className="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M19 14l-7 7m0 0l-7-7m7 7V3" />
              </svg>
            </button>
          </div>
        )}
      </div>

      {/* ツール実行確認ペーン */}
      {/* tool_status is a legacy-agent endpoint. Waiting for bootstrap avoids an
          unnecessary tunnel request while ACP transport/history is being detected. */}
      {sessionId && isInitialLoadComplete && !acpInfo && (
        <ToolExecutionPane sessionId={sessionId} agentStatus={agentStatus?.status} />
      )}

      {/* Input */}
      <div className="bg-white dark:bg-gray-900 border-t border-gray-200 dark:border-gray-700 px-4 sm:px-6 py-3 flex-shrink-0">
        {sessionId && rewindNoticeSession === sessionId && (
          <Alert tone="success" role="status" className="mb-3">会話を巻き戻しました。ワークスペースをチェックポイントに戻しました。</Alert>
        )}
        {/* Control Panel */}
        {showControlPanel && (
          <div className="mb-4 p-3 bg-gray-50 dark:bg-gray-800 border border-gray-200 dark:border-gray-700 rounded-md">
            <h3 className="text-sm font-medium text-gray-900 dark:text-white mb-3">Agent Controls</h3>
            <div className="flex flex-wrap gap-2">
              {/* Arrow Up Button */}
              <button
                onClick={sendArrowUp}
                disabled={!isConnected || isLoading}
                className="px-2 py-1 bg-blue-600 hover:bg-blue-700 disabled:bg-gray-300 dark:disabled:bg-gray-600 text-white text-xs rounded-md transition-colors disabled:cursor-not-allowed flex items-center space-x-1"
                title="Send Up Arrow Key"
              >
                <svg className="w-3 h-3" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M5 15l7-7 7 7" />
                </svg>
                <span>↑</span>
              </button>
              
              {/* Arrow Down Button */}
              <button
                onClick={sendArrowDown}
                disabled={!isConnected || isLoading}
                className="px-2 py-1 bg-blue-600 hover:bg-blue-700 disabled:bg-gray-300 dark:disabled:bg-gray-600 text-white text-xs rounded-md transition-colors disabled:cursor-not-allowed flex items-center space-x-1"
                title="Send Down Arrow Key"
              >
                <svg className="w-3 h-3" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M19 9l-7 7-7-7" />
                </svg>
                <span>↓</span>
              </button>
              
              {/* Enter Button */}
              <button
                onClick={sendEnterKey}
                disabled={!isConnected || isLoading}
                className="px-2 py-1 bg-green-600 hover:bg-green-700 disabled:bg-gray-300 dark:disabled:bg-gray-600 text-white text-xs rounded-md transition-colors disabled:cursor-not-allowed flex items-center space-x-1"
                title="Send Enter Key"
              >
                <svg className="w-3 h-3" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" />
                </svg>
                <span>Enter</span>
              </button>
              
              {/* ESC Button (existing functionality) */}
              <button
                onClick={sendStopSignal}
                disabled={!isConnected || isLoading}
                className="px-2 py-1 bg-red-600 hover:bg-red-700 disabled:bg-gray-300 dark:disabled:bg-gray-600 text-white text-xs rounded-md transition-colors disabled:cursor-not-allowed flex items-center space-x-1"
                title="Send ESC Key (Force Stop)"
              >
                <svg className="w-3 h-3" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                  <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M10 14l2-2m0 0l2-2m-2 2l-2-2m2 2l2 2m7-2a9 9 0 11-18 0 9 9 0 0118 0z" />
                </svg>
                <span>ESC</span>
              </button>

            </div>
          </div>
        )}

        {showSessionInfo && (
          <div className="relative mb-3 grid gap-2 rounded-md border border-gray-200 bg-gray-50 p-3 pr-10 text-xs dark:border-gray-700 dark:bg-gray-800">
            <button
              type="button"
              onClick={() => setShowSessionInfo(false)}
              className="absolute right-2 top-2 rounded-md p-1 text-gray-500 transition-colors hover:bg-gray-200 hover:text-gray-700 focus:outline-none focus:ring-2 focus:ring-blue-500 dark:text-gray-400 dark:hover:bg-gray-700 dark:hover:text-gray-200"
              aria-label="セッション情報を閉じる"
              title="閉じる"
            >
              <svg className="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
                <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
              </svg>
            </button>
            <div className="grid grid-cols-[7.5rem_minmax(0,1fr)] gap-2">
              <span className="text-gray-500 dark:text-gray-400">Session ID</span>
              <span className="break-all font-mono text-gray-900 dark:text-gray-100">{sessionId || '-'}</span>
            </div>
            <div className="grid grid-cols-[7.5rem_minmax(0,1fr)] gap-2">
              <span className="text-gray-500 dark:text-gray-400">Agent Type</span>
              <span className="break-all text-gray-900 dark:text-gray-100">{agentType || '-'}</span>
            </div>
            <div className="grid grid-cols-[7.5rem_minmax(0,1fr)] gap-2">
              <span className="text-gray-500 dark:text-gray-400">Status</span>
              <span className="break-all text-gray-900 dark:text-gray-100">{agentStatus?.status || '-'}</span>
            </div>
            <div className="grid grid-cols-[7.5rem_minmax(0,1fr)] gap-2">
              <span className="text-gray-500 dark:text-gray-400">Connection</span>
              <span className="break-all text-gray-900 dark:text-gray-100">{connectionStatusLabel.toLowerCase()}</span>
            </div>
            <div className="grid grid-cols-[7.5rem_minmax(0,1fr)] gap-2">
              <span className="text-gray-500 dark:text-gray-400">Tokens so far</span>
              <span className="break-all text-gray-900 dark:text-gray-100">
                {formatNumber(tokenUsage.total)}
                {tokenUsage.source === 'estimated' ? ' estimated' : ''}
                {tokenUsage.source === 'reported' && tokenUsage.input != null && tokenUsage.output != null
                  ? ` (${formatNumber(tokenUsage.input)} in / ${formatNumber(tokenUsage.output)} out)`
                  : ''}
              </span>
            </div>
            {sessionId && agentAPI && acpInfo?.supportsRewind && (
              <ACPRewindControls
                key={sessionId}
                client={agentAPI}
                sessionId={sessionId}
                acpSessionId={acpInfo?.sessionId}
                disabled={agentStatus?.status === 'running' || !isInitialLoadComplete}
                revision={historyRevision}
                onRewind={refreshAfterRewind}
              />
            )}
            {acpInfo && (
              <>
                <div className="grid grid-cols-[7.5rem_minmax(0,1fr)] gap-2">
                  <span className="text-gray-500 dark:text-gray-400">ACP Session</span>
                  <span className="break-all font-mono text-gray-900 dark:text-gray-100">{acpInfo.sessionId || '-'}</span>
                </div>
                <div className="grid grid-cols-[7.5rem_minmax(0,1fr)] gap-2">
                  <span className="text-gray-500 dark:text-gray-400">Model</span>
                  <span className="break-all text-gray-900 dark:text-gray-100">{acpModelDisplay || '-'}</span>
                </div>
                {acpModelConfigIdForUpdate && (
                  <div className="grid grid-cols-[7.5rem_minmax(0,1fr)] gap-2">
                    <label htmlFor="acp-model-select" className="text-gray-500 dark:text-gray-400 pt-2">
                      Switch Model
                    </label>
                    <div className="min-w-0">
                      <div className="flex gap-2 sm:items-start">
                        <select
                          id="acp-model-select"
                          value={selectedACPModel}
                          onChange={(event) => {
                            setSelectedACPModel(event.target.value);
                            setACPModelMessage(null);
                          }}
                          disabled={isSettingACPModel || pendingACPBooleanId !== null || acpModelOptions.length === 0}
                          className="min-w-0 flex-1 rounded-md border border-gray-300 bg-white px-2 py-1.5 text-xs text-gray-900 focus:border-blue-500 focus:outline-none focus:ring-2 focus:ring-blue-500 disabled:cursor-not-allowed disabled:bg-gray-100 dark:border-gray-600 dark:bg-gray-900 dark:text-gray-100 dark:disabled:bg-gray-700"
                        >
                          {!selectedACPModel && <option value="">モデルを選択</option>}
                          {selectedACPModel && !acpSelectedModel && (
                            <option value={selectedACPModel}>{selectedACPModel}</option>
                          )}
                          {acpModelSelectGroups.map((group, groupIndex) =>
                            group.name ? (
                              <optgroup key={`group:${group.name}:${groupIndex}`} label={group.name}>
                                {group.options.map(option => (
                                  <option key={`model:${option.value}`} value={option.value}>
                                    {configChoiceLabel(option.label, option.value, acpAgentModelOptions.includes(option) ? acpModelConfigOption : null)}
                                  </option>
                                ))}
                              </optgroup>
                            ) : (
                              group.options.map(option => (
                                <option key={`model:${option.value}`} value={option.value}>
                                  {configChoiceLabel(option.label, option.value, acpAgentModelOptions.includes(option) ? acpModelConfigOption : null)}
                                </option>
                              ))
                            )
                          )}
                        </select>
                        <button
                          type="button"
                          onClick={handleSetACPModel}
                          disabled={
                            isSettingACPModel ||
                            pendingACPBooleanId !== null ||
                            !selectedACPModel ||
                            selectedACPModel === acpCurrentModelValue
                          }
                          className="shrink-0 rounded-md bg-blue-600 px-3 py-1.5 text-xs font-medium text-white transition-colors hover:bg-blue-700 disabled:cursor-not-allowed disabled:bg-gray-300 dark:disabled:bg-gray-600"
                        >
                          {isSettingACPModel ? 'Applying...' : 'Apply'}
                        </button>
                      </div>
                      {acpModelOptions.length === 0 && (
                        <p className="mt-1 text-[11px] text-gray-500 dark:text-gray-400">
                          エージェントがモデル候補を提示していません。セッションプロファイルの「モデル候補」で切り替え候補を設定できます。
                        </p>
                      )}
                      {acpProfileModelOptions.length > 0 && (
                        <p className="mt-1 text-[11px] text-amber-600 dark:text-amber-400">
                          プロファイルのモデル候補 {acpProfileModelOptions.length} 件はエージェントが提示していないため、切り替えできない場合があります。
                        </p>
                      )}
                      {acpSelectedModel?.description && (
                        <p className="mt-1 text-[11px] text-gray-500 dark:text-gray-400">
                          {acpModelOptions.find(option => option.value === selectedACPModel)?.description}
                        </p>
                      )}
                      {acpSelectedModel?.reasoningEfforts && acpSelectedModel.reasoningEfforts.length > 0 && (
                        <p className="mt-1 text-[11px] text-gray-500 dark:text-gray-400">
                          推論レベル: {acpSelectedModel.reasoningEfforts.join(', ')}
                        </p>
                      )}
                      {acpModelMessage && (
                        <p className={`mt-1 text-[11px] ${acpModelMessage === 'Model updated' ? 'text-green-600 dark:text-green-400' : 'text-red-600 dark:text-red-400'}`}>
                          {acpModelMessage}
                        </p>
                      )}
                    </div>
                  </div>
                )}
                {acpEffortConfigId && acpEffortOptions.length > 0 && (
                  <div className="grid grid-cols-[7.5rem_minmax(0,1fr)] gap-2">
                    <label htmlFor="acp-effort-select" className="pt-2 text-gray-500 dark:text-gray-400">
                      Effort
                    </label>
                    <div className="min-w-0">
                      <div className="flex flex-col gap-2 sm:flex-row sm:items-start">
                        <select
                          id="acp-effort-select"
                          value={selectedACPEffort}
                          onChange={(event) => setSelectedACPEffort(event.target.value)}
                          disabled={isSettingACPEffort || agentStatus?.status === 'running'}
                          className="min-w-0 flex-1 rounded-md border border-gray-300 bg-white px-2 py-1.5 text-xs text-gray-900 focus:border-blue-500 focus:outline-none focus:ring-2 focus:ring-blue-500 disabled:cursor-not-allowed disabled:bg-gray-100 dark:border-gray-600 dark:bg-gray-900 dark:text-gray-100 dark:disabled:bg-gray-700"
                        >
                          {acpEffortOptions.map(option => (
                            <option key={`effort:${option.value}`} value={option.value}>
                              {configChoiceLabel(option.label, option.value, acpEffortConfigOption)}
                            </option>
                          ))}
                        </select>
                        <button
                          type="button"
                          onClick={handleSetACPEffort}
                          disabled={
                            isSettingACPEffort ||
                            pendingACPBooleanId !== null ||
                            agentStatus?.status === 'running' ||
                            !selectedACPEffort ||
                            selectedACPEffort === acpCurrentEffortValue
                          }
                          className="shrink-0 rounded-md bg-blue-600 px-3 py-1.5 text-xs font-medium text-white transition-colors hover:bg-blue-700 disabled:cursor-not-allowed disabled:bg-gray-300 dark:disabled:bg-gray-600"
                        >
                          {isSettingACPEffort ? 'Applying...' : 'Apply'}
                        </button>
                      </div>
                      {acpEffortMessage && (
                        <p className={`mt-1 text-[11px] ${acpEffortMessage === 'Effort updated' ? 'text-green-600 dark:text-green-400' : 'text-red-600 dark:text-red-400'}`}>
                          {acpEffortMessage}
                        </p>
                      )}
                    </div>
                  </div>
                )}
                {acpInfo.configOptions?.filter(option => option.type === 'boolean').map(option => {
                  const id = getACPConfigOptionId(option);
                  if (!id) return null;
                  const current = option.currentValue ?? option.value;
                  return (
                    <label key={id} className="grid grid-cols-[7.5rem_minmax(0,1fr)] items-center gap-2">
                      <span className="text-gray-500 dark:text-gray-400">{option.name || id}</span>
                      <select
                        value={typeof current === 'boolean' ? String(current) : ''}
                        onChange={event => void handleSetACPBoolean(id, event.target.value === 'true')}
                        disabled={pendingACPBooleanId !== null || isSettingACPModel || isSettingACPEffort}
                        className="min-w-0 rounded-md border border-gray-300 bg-white px-2 py-1.5 text-xs text-gray-900 dark:border-gray-600 dark:bg-gray-900 dark:text-gray-100"
                      >
                        {typeof current !== 'boolean' && <option value="" disabled>未設定</option>}
                        <option value="true">{configChoiceLabel('オン', true, option)}</option>
                        <option value="false">{configChoiceLabel('オフ', false, option)}</option>
                      </select>
                    </label>
                  );
                })}
                {acpBooleanError && <p role="alert" className="text-red-600 dark:text-red-400">{acpBooleanError}</p>}
                <div className="grid grid-cols-[7.5rem_minmax(0,1fr)] gap-2">
                  <span className="text-gray-500 dark:text-gray-400">ACP Status</span>
                  <span className="break-all text-gray-900 dark:text-gray-100">{acpInfo.status || '-'}</span>
                </div>
              </>
            )}
          </div>
        )}
        
        {forkId && (
          <button type="button" className="mb-2 text-sm text-blue-600 underline" onClick={() => openFork()}>元の会話に戻る</button>
        )}

        {sessionId && (
          <HerdrTerminalPanel
            client={agentAPI}
            sessionId={sessionId}
            selectedTerminal={selectedHerdrTerminal}
            onSelectTerminal={setSelectedHerdrTerminal}
            refreshToken={herdrRefreshToken}
          />
        )}

        {sessionId && (pendingQuestion?.sessionId === sessionId ||
          (permissionState?.sessionId === sessionId && permissionState.requests.length > 0) ||
          (elicitationState?.sessionId === sessionId && elicitationState.requests.length > 0)) && (
          <div className="mb-3 max-h-[35dvh] space-y-2 overflow-y-auto">
            {pendingQuestion?.sessionId === sessionId && pendingQuestion.action.content?.questions && (
              <AgentQuestionCard
                key={`${sessionId}:question:${pendingQuestion.action.tool_use_id}`}
                questions={pendingQuestion.action.content.questions}
                onSubmit={answers => submitQuestion(sessionId, answers)}
              />
            )}
            {permissionState?.sessionId === sessionId && permissionState.requests.map(({ rpcId, action, sessionId: owner }) => (
              <AgentQuestionCard
                key={`${sessionId}:permission:${rpcId}`}
                permission
                questions={(action.content?.questions ?? []).map(question =>
                  owner && owner !== acpInfo?.sessionId ? { ...question, header: owner } : question
                )}
                onSubmit={answers => submitPermission(sessionId, rpcId, String(answers[0]))}
              />
            ))}
            {elicitationState?.sessionId === sessionId && elicitationState.requests.map(request => (
              <ACPElicitationCard
                key={request.id}
                request={request}
                owner={request.sessionId !== acpInfo?.sessionId ? request.sessionId : undefined}
                onReply={async (result: ACPElicitationResult) => {
                  const acpServer = acpServerClientRef.current;
                  if (acpServerEnabled && acpServer) {
                    await acpServer.replyToElicitation(sessionId, request.id, result);
                  } else if (agentAPIRef.current) {
                    await agentAPIRef.current.replyToACPElicitation(sessionId, request.id, result);
                  } else {
                    throw new Error('ACP connection unavailable');
                  }
                }}
              />
            ))}
          </div>
        )}

        <div className="flex items-start space-x-2 sm:space-x-3">
          <div className="flex-shrink-0">
            <div className="w-7 h-7 sm:w-8 sm:h-8 rounded-full bg-blue-500 text-white flex items-center justify-center">
              <svg className="w-3 h-3 sm:w-4 sm:h-4" fill="currentColor" viewBox="0 0 24 24">
                <path d="M12 12c2.21 0 4-1.79 4-4s-1.79-4-4-4-4 1.79-4 4 1.79 4 4 4zm0 2c-2.67 0-8 1.34-8 4v2h16v-2c0-2.66-5.33-4-8-4z"/>
              </svg>
            </div>
          </div>
          <div className="relative min-w-0 flex-1">
            {secretFeedback && (
              <div className="mb-2 flex items-start justify-between rounded-md border border-emerald-200 bg-emerald-50 px-3 py-2 text-xs text-emerald-800 dark:border-emerald-800 dark:bg-emerald-950/40 dark:text-emerald-200">
                <span>{secretFeedback}</span>
                <button type="button" onClick={() => setSecretFeedback(null)} aria-label="通知を閉じる" className="ml-3 font-bold">×</button>
              </div>
            )}
            {!selectedHerdrTerminal && attachedImages.length > 0 && (
              <div className="mb-2 flex flex-wrap gap-2">
                {attachedImages.map((image, index) => (
                  <div key={`${image.name}:${index}`} className="relative">
                    {/* eslint-disable-next-line @next/next/no-img-element */}
                    <img
                      src={`data:${image.mimeType};base64,${image.data}`}
                      alt={image.name}
                      className="h-20 w-20 rounded-md border border-gray-300 object-cover dark:border-gray-600"
                    />
                    <button
                      type="button"
                      onClick={() => setAttachedImages(prev => prev.filter((_, itemIndex) => itemIndex !== index))}
                      className="absolute -right-2 -top-2 flex h-6 w-6 items-center justify-center rounded-full bg-gray-800 text-xs text-white shadow"
                      aria-label={`${image.name} を削除`}
                    >
                      ×
                    </button>
                  </div>
                ))}
              </div>
            )}
            <input
              ref={imageInputRef}
              type="file"
              accept="image/*"
              multiple
              className="hidden"
              onChange={(event) => void handleImageSelection(event.target.files)}
              aria-label="画像を添付"
            />
            <textarea
              ref={messageInputRef}
              aria-label="Message"
              value={inputValue}
              onChange={(e) => setInputValue(e.target.value)}
              onKeyDown={handleKeyDown}
              onPaste={selectedHerdrTerminal ? undefined : handleImagePaste}
              onFocus={() => {
                // テンプレートの自動表示を無効化
              }}
              onBlur={() => {
                setTimeout(() => setShowTemplates(false), 150);
              }}
              placeholder={
                !isConnected || !isInitialLoadComplete
                  ? "Connecting..."
                  : selectedHerdrTerminal
                    ? "選択した Herdr エージェントへ送信..."
                    : foregroundRunning
                    ? "Agent is running, please wait..."
                    : "Write a comment..."
              }
              className="w-full resize-none border border-gray-300 dark:border-gray-600 rounded-md px-3 py-2 bg-white dark:bg-gray-800 text-gray-900 dark:text-gray-100 placeholder-gray-500 dark:placeholder-gray-400 focus:outline-none focus:ring-2 focus:ring-blue-500 focus:border-blue-500 min-h-[80px]"
              rows={3}
              disabled={!isConnected || !isInitialLoadComplete || (selectedHerdrTerminal ? isHerdrActionPending : isLoading || foregroundRunning)}
            />
            {showTemplates && templates.length > 0 && (
              <div className="absolute z-50 w-full bottom-full mb-1 bg-white dark:bg-gray-800 border border-gray-300 dark:border-gray-600 rounded-md shadow-lg max-h-60 overflow-y-auto">
                <div className="px-3 py-2 text-xs text-gray-500 dark:text-gray-400 border-b border-gray-200 dark:border-gray-700">
                  メッセージテンプレート
                </div>
                {templates.map((template) => (
                  <button
                    key={template.id}
                    type="button"
                    onClick={() => {
                      setInputValue(template.content);
                      setShowTemplates(false);
                    }}
                    className="w-full text-left px-3 py-3 hover:bg-gray-100 dark:hover:bg-gray-700 text-gray-900 dark:text-white border-b border-gray-100 dark:border-gray-700 last:border-b-0"
                  >
                    <div className="font-medium text-sm">{template.name}</div>
                    <div className="line-clamp-2 text-xs text-gray-600 dark:text-gray-400 mt-1">
                      {template.content}
                    </div>
                  </button>
                ))}
              </div>
            )}
            <div className="mt-3 flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
              <div className="text-xs text-gray-500 dark:text-gray-400 hidden sm:block">
                {(() => {
                  const enterKeyBehavior = getEnterKeyBehavior();
                  const isMac = typeof window !== 'undefined' && navigator.platform.includes('Mac');
                  const modifierKey = isMac ? '⌘' : 'Ctrl';

                  if (enterKeyBehavior === 'send') {
                    return `Press Enter to send, ${modifierKey}+Enter for new line`;
                  } else {
                    return `Press ${modifierKey}+Enter to send, Enter for new line`;
                  }
                })()}
              </div>
              <div className="text-xs text-gray-500 dark:text-gray-400 block sm:hidden">
                {(() => {
                  const enterKeyBehavior = getEnterKeyBehavior();
                  const isMac = typeof window !== 'undefined' && navigator.platform.includes('Mac');
                  const modifierKey = isMac ? '⌘' : 'Ctrl';

                  if (enterKeyBehavior === 'send') {
                    return `Enter: send`;
                  } else {
                    return `${modifierKey}+Enter: send`;
                  }
                })()}
              </div>
              <div className="flex w-full items-center justify-end gap-2 sm:w-auto">
                <button
                  type="button"
                  onClick={() => {
                    setError(null);
                    setSecretFeedback(null);
                    setShowSecretModal(true);
                    void loadSessionSecrets();
                  }}
                  disabled={!isConnected || !isInitialLoadComplete || !sessionId}
                  className="rounded-md bg-amber-600 px-2 py-2 text-xs text-white transition-colors hover:bg-amber-700 disabled:cursor-not-allowed disabled:bg-gray-300 dark:disabled:bg-gray-600"
                  title="このセッションへ一度だけ取得できる秘匿情報を渡す"
                  aria-label="秘匿情報を渡す"
                >
                  <svg className="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
                    <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 11V7a4 4 0 00-8 0v4m2 0h12a2 2 0 012 2v7H4v-7a2 2 0 012-2h2m4 4v2" />
                  </svg>
                </button>
                {isACPSession && (
                  <button
                    type="button"
                    onClick={() => imageInputRef.current?.click()}
                    disabled={!!selectedHerdrTerminal || !isConnected || isLoading || foregroundRunning || attachedImages.length >= 4}
                    className="rounded-md bg-sky-600 px-2 py-2 text-xs text-white transition-colors hover:bg-sky-700 disabled:cursor-not-allowed disabled:bg-gray-300 dark:disabled:bg-gray-600"
                    title="画像をアップロード（最大4枚、ペースト対応）"
                    aria-label="画像を添付"
                  >
                    <svg className="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
                      <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M12 15V3m0 0L8 7m4-4 4 4" />
                      <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M5 13v5a2 2 0 002 2h14a2 2 0 002-2v-5" />
                    </svg>
                  </button>
                )}
                <div className="relative">
                  <button
                    type="button"
                    onClick={() => setShowComposerMenu(prev => !prev)}
                    disabled={!isConnected}
                    className="flex items-center rounded-md bg-gray-600 px-2 py-2 text-xs text-white transition-colors hover:bg-gray-700 disabled:cursor-not-allowed disabled:bg-gray-300 dark:disabled:bg-gray-600"
                    title="その他の操作"
                    aria-label="その他の操作"
                    aria-expanded={showComposerMenu}
                  >
                    <svg className="h-4 w-4" fill="currentColor" viewBox="0 0 24 24" aria-hidden="true">
                      <circle cx="5" cy="12" r="2" />
                      <circle cx="12" cy="12" r="2" />
                      <circle cx="19" cy="12" r="2" />
                    </svg>
                  </button>
                  {showComposerMenu && (
                    <div className="absolute bottom-full right-0 z-40 mb-2 w-56 max-w-[65vw] max-h-[60vh] overflow-y-auto rounded-md border border-gray-200 bg-white py-1 shadow-lg dark:border-gray-700 dark:bg-gray-800">
                      {acpInfo?.cursorForks && forkableCursors.length > 0 && (
                        <section className="space-y-2 border-b px-3 py-2 text-left text-sm text-gray-700 dark:border-gray-700 dark:text-gray-200">
                          <label className="block">
                            分岐元
                            <select className="mt-1 w-full rounded border bg-white p-1 dark:bg-gray-800"
                              value={canForkSelectedCursor ? forkCursor : ''} disabled={forkPending}
                              onChange={event => {
                                setSelectedCursor(event.target.value);
                                setForkError('');
                                setWorkspaceSaved(false);
                              }}>
                              {!canForkSelectedCursor && <option value="" disabled>チェックポイントを選択</option>}
                              {forkableCursors.map((cursor, index) => (
                                <option key={cursor.cursorId} value={cursor.cursorId}>チェックポイント {index + 1}</option>
                              ))}
                            </select>
                          </label>
                          <button type="button" className="block text-blue-600 disabled:text-gray-400 dark:text-blue-400"
                            disabled={forkPending || !canForkSelectedCursor || foregroundRunning}
                            onClick={() => { setCreatingWorkspace(false); void forkConversation(); }}>
                            {forkPending && !creatingWorkspace ? '分岐中…' : '会話を分岐'}
                          </button>
                          {creatingWorkspace && (
                            <>
                              <input className="w-full rounded border bg-transparent p-1" aria-label="ワークスペース名" placeholder="ワークスペース名"
                                value={workspaceName} disabled={forkPending} onChange={event => setWorkspaceName(event.target.value)} />
                              <p className="text-xs">選択した会話と現在のファイルを保存します。</p>
                            </>
                          )}
                          <button type="button" className="block text-blue-600 disabled:text-gray-400 dark:text-blue-400"
                            disabled={forkPending || !canForkSelectedCursor || foregroundRunning || (creatingWorkspace && !workspaceName.trim())}
                            onClick={() => creatingWorkspace ? void forkConversation(true) : setCreatingWorkspace(true)}>
                            {forkPending && creatingWorkspace ? '作成中…' : 'ワークスペースを作成'}
                          </button>
                          {forkPending && <p role="status" className="text-xs">分岐先を準備しています。数分かかる場合があります。</p>}
                          {workspaceSaved && <p role="status">ワークスペースを作成しました。</p>}
                        </section>
                      )}
                      {forkError && <p className="px-3 text-sm text-red-600" role="alert">{forkError}</p>}
                      <button
                        type="button"
                        onClick={() => {
                          if (isACPSession) setShowSessionInfo(prev => !prev);
                          else setShowControlPanel(prev => !prev);
                          setShowComposerMenu(false);
                        }}
                        className="w-full px-3 py-2 text-left text-sm text-gray-700 hover:bg-gray-100 dark:text-gray-200 dark:hover:bg-gray-700"
                      >
                        セッション情報
                      </button>
                      <button
                        type="button"
                        onClick={() => {
                          setShowFontSettings(true);
                          setShowComposerMenu(false);
                        }}
                        className="w-full px-3 py-2 text-left text-sm text-gray-700 hover:bg-gray-100 dark:text-gray-200 dark:hover:bg-gray-700"
                      >
                        文字表示設定
                      </button>
                      <button
                        type="button"
                        onClick={() => {
                          setShowTemplateModal(true);
                          setShowComposerMenu(false);
                        }}
                        disabled={isLoading}
                        className="w-full px-3 py-2 text-left text-sm text-gray-700 hover:bg-gray-100 disabled:cursor-not-allowed disabled:text-gray-400 dark:text-gray-200 dark:hover:bg-gray-700"
                      >
                        履歴・テンプレート
                      </button>
                    </div>
                  )}
                </div>

                {selectedHerdrTerminal && (
                  <button
                    type="button"
                    onClick={() => void interruptSelectedHerdr()}
                    disabled={isHerdrActionPending || !isConnected}
                    className="shrink-0 rounded-md bg-red-600 px-3 py-2 text-sm font-medium text-white hover:bg-red-700 disabled:cursor-not-allowed disabled:bg-gray-300 dark:disabled:bg-gray-600"
                  >
                    中断
                  </button>
                )}
                <button
                  onClick={() => void sendComposerMessage()}
                  disabled={!isConnected || (!!forkId && !acpInfo?.sessionId) || (selectedHerdrTerminal ? isHerdrActionPending || !inputValue.trim() : isLoading || (!inputValue.trim() && attachedImages.length === 0) || foregroundRunning)}
                  aria-label="Send"
                  className="shrink-0 px-3 sm:px-4 py-2 bg-green-600 text-white rounded-md hover:bg-green-700 focus:outline-none focus:ring-2 focus:ring-green-500 focus:ring-offset-2 disabled:bg-gray-300 dark:disabled:bg-gray-600 disabled:cursor-not-allowed text-sm font-medium"
                >
                  {selectedHerdrTerminal ? (isHerdrActionPending ? '送信中...' : 'Herdrへ送信') : (isLoading ? 'Sending...' : 'Comment')}
                </button>
              </div>
            </div>
          </div>
        </div>

      </div>

        </div> {/* end: Chat content column */}
      </div> {/* end: Body (sidebar + chat) */}

      {/* Template Selection Modal */}
      {showSecretModal && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black bg-opacity-50 p-4"
          onClick={(event) => {
            if (event.target === event.currentTarget) closeSecretModal();
          }}
        >
          <div className="w-full max-w-lg rounded-lg bg-white shadow-xl dark:bg-gray-800">
            <div className="flex items-center justify-between border-b border-gray-200 px-6 py-4 dark:border-gray-700">
              <h2 className="text-lg font-semibold text-gray-900 dark:text-white">秘匿情報を一度だけ渡す</h2>
              <button
                type="button"
                onClick={closeSecretModal}
                disabled={isRegisteringSecret}
                aria-label="閉じる"
                className="text-gray-400 hover:text-gray-600 disabled:cursor-not-allowed dark:hover:text-gray-200"
              >
                ×
              </button>
            </div>
            <div className="space-y-4 px-6 py-5">
              <p className="text-sm text-gray-600 dark:text-gray-300">
                値はチャット履歴やブラウザには保存されません。エージェントが取得すると取得済みになり、人間が許可するまで再取得できません。
              </p>
              {isLoadingSessionSecrets && <p className="text-sm text-gray-500">登録済み情報を確認中…</p>}
              {sessionSecrets.filter(secret => secret.status === 'consumed').map(secret => (
                <div key={secret.secret_id} className="space-y-2 rounded-md border border-amber-200 bg-amber-50 px-3 py-3 text-sm text-amber-900 dark:border-amber-800 dark:bg-amber-950/40 dark:text-amber-100">
                  <p>取得済みの秘匿情報（{new Date(secret.consumed_at || secret.created_at).toLocaleString()}）を、もう一度だけ取得できるようにします。</p>
                  <button type="button" onClick={() => void reauthorizeOneTimeSecret(secret.secret_id)} disabled={isRegisteringSecret} className="rounded-md border border-amber-500 px-3 py-2 font-medium hover:bg-amber-100 disabled:cursor-not-allowed disabled:opacity-50 dark:hover:bg-amber-900">
                    {isRegisteringSecret ? '許可中…' : '再取得を許可'}
                  </button>
                </div>
              ))}
              <label className="block text-sm font-medium text-gray-700 dark:text-gray-200">
                秘匿情報
                <textarea
                  value={secretValue}
                  onChange={(event) => setSecretValue(event.target.value)}
                  rows={5}
                  maxLength={65536}
                  autoComplete="off"
                  spellCheck={false}
                  autoFocus
                  aria-label="一度だけ渡す秘匿情報"
                  className="mt-1 w-full resize-y rounded-md border border-gray-300 bg-white px-3 py-2 font-mono text-sm text-gray-900 focus:border-amber-500 focus:outline-none focus:ring-2 focus:ring-amber-500 dark:border-gray-600 dark:bg-gray-900 dark:text-gray-100"
                />
              </label>
              <label className="block text-sm font-medium text-gray-700 dark:text-gray-200">
                有効期限
                <select
                  value={secretLifetime}
                  onChange={(event) => setSecretLifetime(Number(event.target.value))}
                  className="mt-1 w-full rounded-md border border-gray-300 bg-white px-3 py-2 text-sm text-gray-900 dark:border-gray-600 dark:bg-gray-900 dark:text-gray-100"
                >
                  <option value={600}>10分</option>
                  <option value={1800}>30分</option>
                  <option value={3600}>60分</option>
                </select>
              </label>
            </div>
            <div className="flex justify-end gap-2 border-t border-gray-200 px-6 py-4 dark:border-gray-700">
              <button type="button" onClick={closeSecretModal} disabled={isRegisteringSecret} className="rounded-md border border-gray-300 px-4 py-2 text-sm text-gray-700 hover:bg-gray-50 disabled:cursor-not-allowed dark:border-gray-600 dark:text-gray-200 dark:hover:bg-gray-700">
                キャンセル
              </button>
              <button type="button" onClick={() => void registerOneTimeSecret()} disabled={!secretValue || isRegisteringSecret} className="rounded-md bg-amber-600 px-4 py-2 text-sm font-medium text-white hover:bg-amber-700 disabled:cursor-not-allowed disabled:bg-gray-300 dark:disabled:bg-gray-600">
                {isRegisteringSecret ? '登録中…' : '一度だけ渡す'}
              </button>
            </div>
          </div>
        </div>
      )}

      {showTemplateModal && (
        <div 
          className="fixed inset-0 bg-black bg-opacity-50 flex items-center justify-center z-50 p-4"
          onClick={(e) => {
            if (e.target === e.currentTarget) {
              setShowTemplateModal(false)
            }
          }}
        >
          <div className="bg-white dark:bg-gray-800 rounded-lg shadow-xl max-w-2xl w-full max-h-[80vh] overflow-hidden">
            <div className="px-6 py-4 border-b border-gray-200 dark:border-gray-700">
              <div className="flex items-center justify-between">
                <h2 className="text-lg font-semibold text-gray-900 dark:text-white">テンプレートから選択</h2>
                <button
                  onClick={() => setShowTemplateModal(false)}
                  className="text-gray-400 hover:text-gray-500 dark:hover:text-gray-300"
                >
                  <svg className="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                    <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
                  </svg>
                </button>
              </div>
            </div>
            
            <div className="overflow-y-auto max-h-[calc(80vh-8rem)]">
              {/* Recent Messages Section */}
              {recentMessages.length > 0 && (
                <div className="px-6 py-4 border-b border-gray-200 dark:border-gray-700">
                  <h3 className="text-sm font-medium text-gray-700 dark:text-gray-300 mb-3">最近のメッセージ</h3>
                  <div className="space-y-2">
                    {recentMessages.map((message, index) => (
                      <button
                        key={index}
                        onClick={() => {
                          setInputValue(message);
                          setShowTemplateModal(false);
                        }}
                        className="w-full text-left px-3 py-2 bg-gray-50 dark:bg-gray-700 hover:bg-gray-100 dark:hover:bg-gray-600 rounded-md transition-colors"
                      >
                        <div className="text-sm text-gray-900 dark:text-white line-clamp-2">
                          {message}
                        </div>
                      </button>
                    ))}
                  </div>
                </div>
              )}
              
              {/* Templates Section */}
              <div className="px-6 py-4">
                <h3 className="text-sm font-medium text-gray-700 dark:text-gray-300 mb-3">テンプレート</h3>
                {templates.length > 0 ? (
                  <div className="space-y-2">
                    {templates.map((template) => (
                      <button
                        key={template.id}
                        onClick={() => {
                          setInputValue(template.content);
                          setShowTemplateModal(false);
                        }}
                        className="w-full text-left px-3 py-3 bg-gray-50 dark:bg-gray-700 hover:bg-gray-100 dark:hover:bg-gray-600 rounded-md transition-colors"
                      >
                        <div className="font-medium text-sm text-gray-900 dark:text-white">{template.name}</div>
                        <div className="text-sm text-gray-600 dark:text-gray-400 mt-1 line-clamp-2">
                          {template.content}
                        </div>
                      </button>
                    ))}
                  </div>
                ) : (
                  <div className="text-center py-8 text-gray-500 dark:text-gray-400">
                    <p className="text-sm">テンプレートがありません</p>
                    <button
                      onClick={() => {
                        setShowTemplateModal(false);
                        router.push('/settings?tab=templates');
                      }}
                      className="mt-2 text-sm text-blue-600 dark:text-blue-400 hover:underline"
                    >
                      テンプレートを作成
                    </button>
                  </div>
                )}
              </div>
            </div>
          </div>
        </div>
      )}

      {/* Related Links Modal */}
      {showPRLinks && (
        <div 
          className="fixed inset-0 bg-black bg-opacity-50 flex items-center justify-center z-50 p-4"
          onClick={(e) => {
            if (e.target === e.currentTarget) {
              setShowPRLinks(false)
            }
          }}
        >
          <div className="bg-white dark:bg-gray-800 rounded-lg shadow-xl max-w-2xl w-full max-h-[80vh] overflow-hidden">
            <div className="px-6 py-4 border-b border-gray-200 dark:border-gray-700">
              <div className="flex items-center justify-between">
                <h2 className="text-lg font-semibold text-gray-900 dark:text-white">
                  関連リンク ({relatedLinks.length}件)
                </h2>
                <button
                  onClick={() => setShowPRLinks(false)}
                  className="text-gray-400 hover:text-gray-500 dark:hover:text-gray-300"
                >
                  <svg className="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                    <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
                  </svg>
                </button>
              </div>
            </div>
            
            <div className="overflow-y-auto max-h-[calc(80vh-8rem)] px-6 py-4">
              {relatedLinks.length > 0 ? (
                <div className="space-y-3">
                  {relatedLinks.map((link, index) => {
                    const { domain, number, repoName, isGitHubCom } = getGitHubLinkParts(link.url, link.type);
                    const label = link.type === 'pr' ? 'Pull Request' : 'Issue';
                    const shortLabel = link.type === 'pr' ? 'PR' : 'Issue';
                    
                    return (
                      <div key={index} className="flex min-w-0 items-center justify-between gap-3 p-3 bg-gray-50 dark:bg-gray-700 rounded-md">
                        <div className="flex-1 min-w-0">
                          <div className="break-words [overflow-wrap:anywhere] font-medium text-sm text-gray-900 dark:text-white">
                            {repoName || link.url}
                          </div>
                          <div className="break-words [overflow-wrap:anywhere] text-xs text-gray-500 dark:text-gray-400">
                            {!isGitHubCom && (
                              <span>{domain} • </span>
                            )}
                            {label}{number ? ` #${number}` : ''}
                          </div>
                        </div>
                        <div className="flex flex-shrink-0 items-center space-x-2">
                          <button
                            onClick={() => navigator.clipboard.writeText(link.url)}
                            className="p-1 text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200 rounded"
                            title="URLをコピー"
                          >
                            <svg className="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                              <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M8 16H6a2 2 0 01-2-2V6a2 2 0 012-2h8a2 2 0 012 2v2m-6 12h8a2 2 0 002-2v-8a2 2 0 00-2-2h-8a2 2 0 00-2 2v8a2 2 0 002 2z" />
                            </svg>
                          </button>
                          <a
                            href={link.url}
                            target="_blank"
                            rel="noopener noreferrer"
                            className="inline-flex items-center px-3 py-1 bg-gray-900 hover:bg-gray-800 dark:bg-gray-100 dark:hover:bg-gray-200 text-white dark:text-gray-900 text-xs rounded-md transition-colors"
                          >
                            {shortLabel}
                            <svg className="w-3 h-3 ml-1" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                              <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M10 6H6a2 2 0 00-2 2v10a2 2 0 002 2h10a2 2 0 002-2v-4M14 4h6m0 0v6m0-6L10 14" />
                            </svg>
                          </a>
                        </div>
                      </div>
                    );
                  })}
                </div>
              ) : (
                <div className="text-center py-8 text-gray-500 dark:text-gray-400">
                  <svg className="w-12 h-12 mx-auto mb-3 text-gray-300 dark:text-gray-600" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                    <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={1} d="M8 7h12m0 0l-4-4m4 4l-4 4m0 6H4m0 0l4 4m-4-4l4-4" />
                  </svg>
                  <p className="text-sm">関連リンクが見つかりませんでした</p>
                </div>
              )}
            </div>
          </div>
        </div>
      )}

      {/* Font Settings Popup */}
      {showFontSettings && (
        <div
          className="fixed inset-0 bg-black bg-opacity-50 flex items-center justify-center z-50 p-4"
          onClick={(e) => {
            if (e.target === e.currentTarget) {
              setShowFontSettings(false)
            }
          }}
        >
          <div className="bg-white dark:bg-gray-800 rounded-lg shadow-xl max-w-md w-full">
            <div className="px-6 py-4 border-b border-gray-200 dark:border-gray-700">
              <div className="flex items-center justify-between">
                <h2 className="text-lg font-semibold text-gray-900 dark:text-white">
                  フォント設定
                </h2>
                <button
                  onClick={() => setShowFontSettings(false)}
                  className="text-gray-400 hover:text-gray-500 dark:hover:text-gray-300"
                >
                  <svg className="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                    <path strokeLinecap="round" strokeLinejoin="round" strokeWidth={2} d="M6 18L18 6M6 6l12 12" />
                  </svg>
                </button>
              </div>
            </div>

            <div className="px-6 py-4 space-y-6">
              {/* Font Size Slider */}
              <div>
                <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-2">
                  フォントサイズ: {fontSettings.fontSize}px
                </label>
                <input
                  type="range"
                  min="12"
                  max="20"
                  value={fontSettings.fontSize}
                  onChange={(e) => handleFontSizeChange(parseInt(e.target.value))}
                  className="w-full h-2 bg-gray-200 dark:bg-gray-700 rounded-lg appearance-none cursor-pointer accent-purple-600"
                />
                <div className="flex justify-between text-xs text-gray-500 dark:text-gray-400 mt-1">
                  <span>12px</span>
                  <span>20px</span>
                </div>
              </div>

              {/* Font Family */}
              <div>
                <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-3">
                  フォントファミリー
                </label>
                <div className="space-y-2">
                  <label className={`flex items-center p-3 rounded-lg border cursor-pointer transition-colors ${
                    fontSettings.fontFamily === 'sans-serif'
                      ? 'border-purple-500 bg-purple-50 dark:bg-purple-900/20'
                      : 'border-gray-200 dark:border-gray-700 hover:bg-gray-50 dark:hover:bg-gray-800'
                  }`}>
                    <input
                      type="radio"
                      name="fontFamily"
                      value="sans-serif"
                      checked={fontSettings.fontFamily === 'sans-serif'}
                      onChange={() => handleFontFamilyChange('sans-serif')}
                      className="h-4 w-4 text-purple-600 focus:ring-purple-500"
                    />
                    <div className="ml-3">
                      <span className="block text-sm font-medium text-gray-900 dark:text-white">
                        Sans-serif
                      </span>
                      <span className="block text-xs text-gray-500 dark:text-gray-400">
                        通常のフォント（読みやすさ重視）
                      </span>
                    </div>
                  </label>

                  <label className={`flex items-center p-3 rounded-lg border cursor-pointer transition-colors ${
                    fontSettings.fontFamily === 'monospace'
                      ? 'border-purple-500 bg-purple-50 dark:bg-purple-900/20'
                      : 'border-gray-200 dark:border-gray-700 hover:bg-gray-50 dark:hover:bg-gray-800'
                  }`}>
                    <input
                      type="radio"
                      name="fontFamily"
                      value="monospace"
                      checked={fontSettings.fontFamily === 'monospace'}
                      onChange={() => handleFontFamilyChange('monospace')}
                      className="h-4 w-4 text-purple-600 focus:ring-purple-500"
                    />
                    <div className="ml-3">
                      <span className="block text-sm font-medium text-gray-900 dark:text-white font-mono">
                        Monospace
                      </span>
                      <span className="block text-xs text-gray-500 dark:text-gray-400">
                        等幅フォント（コード表示に適している）
                      </span>
                    </div>
                  </label>
                </div>
              </div>
            </div>

            <div className="px-6 py-4 border-t border-gray-200 dark:border-gray-700">
              <div className="flex justify-end">
                <button
                  onClick={() => setShowFontSettings(false)}
                  className="px-4 py-2 bg-purple-600 hover:bg-purple-700 text-white rounded-md transition-colors"
                >
                  閉じる
                </button>
              </div>
            </div>
          </div>
        </div>
      )}


    </div>
  );
}
