export type AddonCapability =
  | 'schedules.read'
  | 'schedules.create'
  | 'schedules.delete'
  | 'webhooks.read'
  | 'webhooks.create'
  | 'webhooks.delete'
  | 'workspaces.read'

export interface AddonCatalogEntry {
  name: string
  display_name: string
  description?: string
  publisher?: string
  icon_url?: string
  ui_origin: string
  entry_url: string
  access: 'authenticated' | 'admin'
  capabilities: AddonCapability[]
}

export interface AddonCatalogResponse {
  addons: AddonCatalogEntry[]
}

export interface AddonRequestMessage {
  version: 1
  addon: string
  request_id: string
  action: string
  payload?: unknown
}

export interface AddonResponseMessage {
  version: 1
  addon: string
  request_id: string
  ok: boolean
  result?: unknown
  error?: { code: string; message: string }
}
