import type { PendingAction } from '../types/agentapi';

export interface ACPPermission {
  action: PendingAction;
  rpcId: number;
  sessionId?: string;
}

interface PermissionMessage {
  id?: number | string | null;
  method?: string;
  params?: unknown;
}

interface PermissionParams {
  sessionId?: string;
  toolCall?: { toolCallId: string; title?: string };
  options?: { optionId: string; name?: string; description?: string }[];
}

export function permissionFromMessage(message: PermissionMessage): ACPPermission | null {
  if (message.method !== 'session/request_permission' || message.id == null) return null;
  const rpcId = Number(message.id);
  const params = message.params as PermissionParams | undefined;
  if (!Number.isSafeInteger(rpcId) || !params?.options?.length) return null;

  return {
    rpcId,
    sessionId: params.sessionId,
    action: {
      type: 'answer_question',
      tool_use_id: params.toolCall?.toolCallId ?? '',
      content: {
        questions: [{
          question: params.toolCall?.title || 'この操作を許可しますか？',
          header: '',
          options: params.options.map(option => ({
            id: option.optionId,
            label: option.name || option.optionId,
            description: option.description ?? '',
          })),
          multiSelect: false,
        }],
      },
    },
  };
}

export function permissionSnapshot(messages: PermissionMessage[]): ACPPermission[] {
  return messages.map(permissionFromMessage).filter(permission => permission !== null);
}
