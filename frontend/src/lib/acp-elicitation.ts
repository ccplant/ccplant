export type ElicitationValue = string | number | boolean | string[];

type ElicitationChoice = { const: string; title?: string };

export interface ElicitationField {
  type: 'string' | 'number' | 'integer' | 'boolean' | 'array';
  title?: string;
  description?: string;
  default?: ElicitationValue;
  minimum?: number;
  maximum?: number;
  minLength?: number;
  maxLength?: number;
  minItems?: number;
  maxItems?: number;
  format?: string;
  enum?: string[];
  oneOf?: ElicitationChoice[];
  items?: { enum?: string[]; anyOf?: ElicitationChoice[] };
}

export interface ACPElicitation {
  id: string;
  sessionId: string;
  mode: 'form' | 'url';
  status: 'pending' | 'waiting' | 'completed';
  message: string;
  expiresAt: string;
  url?: string;
  requestedSchema?: { required?: string[]; properties: Record<string, ElicitationField> };
}

export type ACPElicitationResult =
  | { action: 'decline' | 'cancel' }
  | { action: 'accept'; content?: Record<string, ElicitationValue> };

export function safeElicitationURL(value?: string): URL | null {
  if (!value || /[\\\r\n\t]/.test(value)) return null;
  try {
    const target = new URL(value);
    return target.protocol === 'https:' && !target.username && !target.password ? target : null;
  } catch {
    return null;
  }
}
