import { describe, expect, it } from 'vitest'
import { workspaceSaveError } from './workspace-save-error'

describe('workspaceSaveError', () => {
  it('distinguishes an unsupported manager from a failed snapshot', () => {
    expect(workspaceSaveError(new Error('template_unsupported'))).toContain('対応していません')
    expect(workspaceSaveError(new Error('failed to preserve template snapshot'))).toContain('再試行')
  })

  it('preserves specific errors from other managers', () => {
    expect(workspaceSaveError(new Error('quota exceeded'))).toBe('quota exceeded')
  })
})
