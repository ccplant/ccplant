import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { prepareSettingsForSave } from '@/types/settings'
import { SecretBindingEditor } from './SecretKeyPicker'

it('sends only the selected key to the named MCP server', () => {
  const onChange = vi.fn()
  render(<SecretBindingEditor servers={['github']} bindings={[]} onChange={onChange}
    secrets={[{ id: 'sec_github', name: 'GitHub', keys: ['other', 'token', 'api', 'host', 'user', 'password'], version: 1, created_at: '', updated_at: '' }]} />)
  expect(screen.queryByLabelText('シークレットとキー')).toBeNull()
  fireEvent.click(screen.getByText('既存のシークレットを使う'))
  fireEvent.change(screen.getByLabelText('MCP サーバー'), { target: { value: 'github' } })
  fireEvent.change(screen.getByLabelText('環境変数名'), { target: { value: 'GITHUB_TOKEN' } })
  fireEvent.change(screen.getByLabelText('キー名で検索'), { target: { value: 'TOK' } })
  expect(screen.queryByText('GitHub / other')).toBeNull()
  fireEvent.change(screen.getByLabelText('シークレットとキー'), { target: { value: '1' } })
  fireEvent.click(screen.getByRole('button', { name: '割り当てを追加' }))
  const pending = onChange.mock.calls[0][0]
  expect(prepareSettingsForSave({ pending_bindings: pending }).secret_bindings).toEqual([
    { kind: 'mcp_env', server: 'github', name: 'GITHUB_TOKEN', secret_id: 'sec_github', key: 'token' },
  ])
  expect(prepareSettingsForSave({ secret_bindings: pending }).secret_bindings).toBeUndefined()
})

const secrets = [{ id: 'sec', name: 'GitHub', keys: ['old', 'new'], version: 1, created_at: '', updated_at: '' }]

it('shows the replaced key and restores the saved mapping on undo', () => {
  const onChange = vi.fn()
  const saved = [{ kind: 'env', name: 'TOKEN', secret_id: 'sec', key: 'old' }]
  const props = { onChange, secrets, saved }
  const { rerender } = render(<SecretBindingEditor {...props} bindings={[]} />)
  fireEvent.click(screen.getByText('既存のシークレットを使う'))
  fireEvent.change(screen.getByLabelText('シークレットとキー'), { target: { value: '1' } })
  fireEvent.change(screen.getByLabelText('環境変数名'), { target: { value: 'TOKEN' } })
  expect(screen.getByText('GitHub / old から変更します。')).toBeTruthy()
  fireEvent.click(screen.getByText('割り当てを変更'))
  rerender(<SecretBindingEditor {...props} bindings={onChange.mock.calls[0][0]} />)
  expect(screen.getByText('未保存')).toBeTruthy()
  fireEvent.click(screen.getByText('取り消す'))
  expect(onChange).toHaveBeenLastCalledWith([])
  rerender(<SecretBindingEditor {...props} bindings={[]} />)
  expect(screen.getByText('保存済み')).toBeTruthy()
  expect(screen.getByText(/GitHub \/ old →/)).toBeTruthy()
})

it('keeps the key but clears the destination when switching to a profile file', () => {
  const onChange = vi.fn()
  render(<SecretBindingEditor profile files={['/tmp/token']} secrets={secrets} bindings={[]} onChange={onChange} />)
  fireEvent.click(screen.getByText('既存のシークレットを使う'))
  fireEvent.change(screen.getByLabelText('シークレットとキー'), { target: { value: '1' } })
  fireEvent.change(screen.getByLabelText('環境変数名'), { target: { value: 'TOKEN' } })
  fireEvent.click(screen.getByText('ファイル'))
  expect(screen.getByText('割り当てを追加')).toBeDisabled()
  fireEvent.change(screen.getByLabelText('セッションファイル'), { target: { value: '/tmp/token' } })
  fireEvent.click(screen.getByText('割り当てを追加'))
  expect(onChange).toHaveBeenCalledWith([{ kind: 'file', name: '/tmp/token', key: 'new', secret_id: 'sec' }])
})
