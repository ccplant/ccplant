import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { prepareSettingsForSave } from '@/types/settings'
import { SecretBindingEditor } from './SecretKeyPicker'

it('sends only the selected key to the named MCP server', () => {
  const onChange = vi.fn()
  render(<SecretBindingEditor servers={['github']} bindings={[]} onChange={onChange}
    secrets={[{ id: 'sec_github', name: 'GitHub', keys: ['token', 'other'], version: 1, created_at: '', updated_at: '' }]} />)
  fireEvent.change(screen.getByLabelText('MCP サーバー'), { target: { value: 'github' } })
  fireEvent.change(screen.getByLabelText('割り当て先の名前'), { target: { value: 'GITHUB_TOKEN' } })
  fireEvent.change(screen.getByLabelText('シークレットとキー'), { target: { value: '0' } })
  fireEvent.click(screen.getByRole('button', { name: '割り当てを追加' }))
  const pending = onChange.mock.calls[0][0]
  expect(prepareSettingsForSave({ pending_bindings: pending }).secret_bindings).toEqual([
    { kind: 'mcp_env', server: 'github', name: 'GITHUB_TOKEN', secret_id: 'sec_github', key: 'token' },
  ])
  expect(prepareSettingsForSave({ secret_bindings: pending }).secret_bindings).toBeUndefined()
})
