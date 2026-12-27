import { ResourceScope } from './agentapi';

// Schedule status types
export type ScheduleStatus = 'active' | 'paused' | 'completed';

// Session configuration for scheduled execution
export interface ScheduleSessionConfig {
  environment?: Record<string, string>;
  environment_keys?: string[];
  tags?: Record<string, string>;
  params?: {
    message?: string;
    github_token?: string;
    model?: string;
    oneshot?: boolean;
    [key: string]: unknown;
  };
  /** When true, reuse an existing active session matching schedule_id instead of creating a new one */
  reuse_session?: boolean;
  /** Message sent to the reused session. Falls back to params.message when empty. */
  reuse_message?: string;
  session_profile_id?: string;
}

// Schedule entity
export interface Schedule {
  config_version?: number
  id: string;
  name: string;
  status: ScheduleStatus;
  scheduled_at?: string;  // ISO8601 for one-time execution
  cron_expr?: string;     // Cron expression for recurring execution
  timezone?: string;      // IANA timezone (e.g., "Asia/Tokyo")
  session_config?: ScheduleSessionConfig;
  next_execution_at?: string;
  last_execution_at?: string;
  last_execution?: ExecutionRecord;
  execution_history?: ExecutionRecord[];
  execution_count?: number;
  created_at: string;
  updated_at: string;
  user_id?: string;
  scope?: ResourceScope;
  team_id?: string;
  labels?: Record<string, string>;
}

// Create schedule request
export interface CreateScheduleRequest {
  name: string;
  scheduled_at?: string;
  cron_expr?: string;
  timezone?: string;
  session_config?: ScheduleSessionConfig;
  scope?: ResourceScope;
  team_id?: string;
  labels?: Record<string, string>;
}

// Update schedule request
export interface UpdateScheduleRequest {
  expected_version?: number
  name?: string;
  scheduled_at?: string;
  cron_expr?: string;
  timezone?: string;
  session_config?: ScheduleSessionConfig;
  status?: ScheduleStatus;
  labels?: Record<string, string>;
}

// Schedule list parameters
export interface ScheduleListParams {
  status?: ScheduleStatus;
  page?: number;
  limit?: number;
  scope?: ResourceScope;
  team_id?: string;
  labels?: Record<string, string>;
}

// Schedule list response
export interface ScheduleListResponse {
  schedules: Schedule[];
  total?: number;
  page?: number;
  limit?: number;
}

// Execution record for a single schedule execution attempt
export interface ExecutionRecord {
  execution_id?: string;
  executed_at: string;
  session_id?: string;
  status: 'success' | 'failed' | 'skipped';
  error?: string;
  session_reused?: boolean;
  retryable?: boolean;
}

// Trigger schedule response
export interface TriggerScheduleResponse {
  session_id: string;
  triggered_at?: string;
  session_reused?: boolean;
}

// Cron preset for UI
export interface CronPreset {
  label: string;
  value: string;
  description?: string;
}

// Common cron presets
export const CRON_PRESETS: CronPreset[] = [
  { label: '毎時', value: '0 * * * *', description: '毎時0分に実行' },
  { label: '毎日 9:00', value: '0 9 * * *', description: '毎日午前9時に実行' },
  { label: '毎日 18:00', value: '0 18 * * *', description: '毎日午後6時に実行' },
  { label: '毎週月曜 9:00', value: '0 9 * * 1', description: '毎週月曜日午前9時に実行' },
  { label: '毎週金曜 17:00', value: '0 17 * * 5', description: '毎週金曜日午後5時に実行' },
  { label: '毎月1日 9:00', value: '0 9 1 * *', description: '毎月1日午前9時に実行' },
];

// Common timezones
export const COMMON_TIMEZONES = [
  { label: '日本標準時 (JST)', value: 'Asia/Tokyo' },
  { label: '協定世界時 (UTC)', value: 'UTC' },
  { label: '米国東部時間 (EST/EDT)', value: 'America/New_York' },
  { label: '米国太平洋時間 (PST/PDT)', value: 'America/Los_Angeles' },
  { label: '中央ヨーロッパ時間 (CET/CEST)', value: 'Europe/Paris' },
  { label: 'シンガポール時間 (SGT)', value: 'Asia/Singapore' },
];
