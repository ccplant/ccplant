import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ExternalSessionManagerList } from '../ExternalSessionManagerList'

beforeEach(() => {
  vi.stubGlobal('confirm', vi.fn(() => true))
})
afterEach(() => { cleanup(); vi.clearAllMocks(); vi.unstubAllGlobals() })

describe('ExternalSessionManagerList acceptance contract', () => {
  it('edits configuration and reissues the selected manager token', () => {
    const onChange = vi.fn()
    const onRegenerate = vi.fn()
    render(<ExternalSessionManagerList
      managers={[{ id: 'manager-fixed', name: 'Deterministic manager', has_connection_token: true }]}
      onChange={onChange} revealedTokens={{}} onRegenerate={onRegenerate}
      regeneratingEsmId={null}
    />)

    fireEvent.click(screen.getByRole('button', { name: '編集' }))
    fireEvent.change(screen.getByDisplayValue('Deterministic manager'), { target: { value: 'Renamed manager' } })
    fireEvent.click(screen.getByRole('button', { name: '更新' }))
    expect(onChange).toHaveBeenCalledWith([{ id: 'manager-fixed', name: 'Renamed manager', has_connection_token: true }])

    expect(screen.getByText('Heartbeat 未到達')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '再発行' }))
    expect(onRegenerate).toHaveBeenCalledWith('manager-fixed')

    fireEvent.click(screen.getByRole('button', { name: '削除' }))
    expect(onChange).toHaveBeenLastCalledWith([])
  })
})
