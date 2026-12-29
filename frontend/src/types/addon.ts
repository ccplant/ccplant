export type AddonCapability =
  | 'schedules.read'
  | 'schedules.create'
  | 'schedules.openchat'
  | 'schedules.delete'
  | 'webhooks.read'
  | 'webhooks.create'
  | 'webhooks.delete'
  | 'session-profiles.read'
  | 'workspaces.read'

export interface AddonTagPolicy {
  /** Tags the trusted broker forces onto created resources and uses as a read selector. */
  required?: Record<string, string>
  /** Non-reserved tag keys that may be sent to and returned from addon code. */
  visible_keys?: string[]
}

export interface AddonPermissionManifest {
  version: 1
  permissions: {
    capabilities: AddonCapability[]
    tag_policy?: AddonTagPolicy
  }
  digest: string
}

export interface AddonCatalogEntry {
  revision?: string
  name: string
  display_name: string
  description?: string
  publisher?: string
  icon_url?: string
  ui_origin: string
  entry_url: string
  access: 'authenticated' | 'admin'
  capabilities: AddonCapability[]
	tag_policy?: AddonTagPolicy
	/** operator registrations may choose resource scope; team registrations are broker-pinned. */
	scope?: 'operator' | 'team'
	team_id?: string
	manageable?: boolean
}

export interface TeamAddon {
	id: string
	team_id: string
	display_name: string
	description?: string
	ui_origin: string
	capabilities: AddonCapability[]
	tag_policy?: AddonTagPolicy
	manifest_digest: string
	enabled: boolean
	created_by: string
	created_at: string
	updated_at: string
}

export interface SystemAddon {
	name: string
	display_name: string
	description?: string
	publisher?: string
	icon_url?: string
	ui_origin: string
	access: 'authenticated' | 'admin'
	capabilities: AddonCapability[]
	tag_policy?: AddonTagPolicy
	manifest_digest: string
	enabled: boolean
	created_by: string
	created_at: string
	updated_at: string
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
