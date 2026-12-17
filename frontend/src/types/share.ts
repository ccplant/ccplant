export type SessionShareMode = 'read_only' | 'read_write';

export interface SessionShareSettings {
  mode: SessionShareMode;
  team_id: string;
}

export interface ShareStatus extends Omit<SessionShareSettings, 'mode'> {
  // An empty mode identifies a previously issued token-based link.
  mode: SessionShareMode | '';
  session_id: string;
  share_url: string;
  created_at: string;
  expires_at: string | null;
  is_expired: boolean;
}

export type SessionAccess = 'direct' | SessionShareMode;
