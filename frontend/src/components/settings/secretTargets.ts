import type { SecretBinding } from '@/types/settings'

export const targetLabels: Record<string, string> = { env: '環境変数', mcp_env: 'MCP 環境変数', mcp_header: 'MCP ヘッダー', file: 'ファイル', credential: '認証情報' }

export const credentialNames: Record<string, string> = {
  claude_oauth: 'Claude OAuth トークン',
  aws_access_key_id: 'AWS アクセスキー ID',
  aws_secret_access_key: 'AWS シークレットアクセスキー',
  codex_api_key: 'Codex API キー',
  claude_api_key: 'Claude API キー',
}

export const formatSecretTarget = (b: SecretBinding) => b.kind === 'credential' ? credentialNames[b.name] ?? b.name : [b.server, targetLabels[b.kind], b.name].filter(Boolean).join(' · ')
