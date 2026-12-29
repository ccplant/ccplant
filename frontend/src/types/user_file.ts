import type { SecretKeyRef } from './settings'

export interface UserFile {
  id: string
  name: string
  path: string
  has_content: boolean
  source?: SecretKeyRef
  permissions: string
  created_at: string
  updated_at: string
}

export interface FileListResponse {
  files: UserFile[]
}

export interface CreateFileRequest {
  source?: SecretKeyRef
  name?: string
  path: string
  content?: string
  permissions?: string
}

export interface UpdateFileRequest {
  source?: SecretKeyRef
  name?: string
  path?: string
  content?: string
  permissions?: string
}
