'use client'

import { APIMCPServerConfig } from '@/types/settings'
import { MCPServerSettings, SettingsPageHeader } from '@/components/settings'
import { SecretBindingEditor } from '@/components/settings/SecretKeyPicker'
import { useSettingsScope } from '../SettingsScopeContext'

export function McpServersSection() {
  const { settings, update, scopeId } = useSettingsScope()

  const handleChange = (mcp_servers: Record<string, APIMCPServerConfig>) => update({ mcp_servers })

  return (
    <>
      <SettingsPageHeader
        title="MCP サーバー"
        description="セッションから利用できる Model Context Protocol サーバーを登録します。"
      />
      <MCPServerSettings servers={settings.mcp_servers} onChange={handleChange} />
      <SecretBindingEditor key={scopeId} scope={scopeId} servers={Object.keys(settings.mcp_servers ?? {})}
        saved={settings.secret_bindings} bindings={settings.pending_bindings ?? []}
        onChange={next => update({ pending_bindings: next.length ? next : undefined })} />
    </>
  )
}
