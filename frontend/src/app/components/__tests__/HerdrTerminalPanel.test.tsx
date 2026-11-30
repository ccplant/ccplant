import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { AgentAPIProxyClient } from '../../../lib/agentapi-proxy-client'
import HerdrTerminalPanel from '../HerdrTerminalPanel'

function createClient(terminals: Array<{ address: string; name: string; state: string }>) {
  return {
    listHerdrTerminals: vi.fn().mockResolvedValue(terminals),
    readHerdrTerminal: vi.fn().mockResolvedValue('agent output'),
    subscribeToHerdrEvents: vi.fn((_sessionId: string, onEvent: () => void) => {
      onEvent()
      return { close: vi.fn() }
    }),
  } as unknown as AgentAPIProxyClient
}

describe('HerdrTerminalPanel', () => {
  afterEach(() => vi.useRealTimers())

  it('renders nothing when there are no Herdr agents', async () => {
    const { container } = render(
      <HerdrTerminalPanel client={createClient([])} sessionId="session-1" selectedTerminal="" onSelectTerminal={vi.fn()} />,
    )

    await waitFor(() => expect(container).toBeEmptyDOMElement())
  })

  it('selects an agent from a compact dropdown and shows its output without adding another composer', async () => {
    const client = createClient([
      { address: 'term-1', name: 'researcher', state: 'running' },
      { address: 'term-2', name: 'reviewer', state: 'idle' },
    ])
    const onSelect = vi.fn()
    const { container, rerender } = render(
      <HerdrTerminalPanel client={client} sessionId="session-1" selectedTerminal="" onSelectTerminal={onSelect} />,
    )

    const agentSelect = await screen.findByRole('combobox', { name: 'Herdr エージェント' })
    expect(container.firstElementChild).toHaveClass('min-w-0', 'max-w-full', 'overflow-hidden')
    expect(screen.getAllByRole('option')).toHaveLength(3)
    fireEvent.change(agentSelect, { target: { value: 'term-1' } })
    expect(onSelect).toHaveBeenCalledWith('term-1')
    expect(screen.queryByRole('textbox')).not.toBeInTheDocument()

    rerender(<HerdrTerminalPanel client={client} sessionId="session-1" selectedTerminal="term-1" onSelectTerminal={onSelect} />)
    expect(await screen.findByText('agent output')).toBeInTheDocument()

    fireEvent.change(screen.getByRole('combobox', { name: 'Herdr エージェント' }), { target: { value: '' } })
    expect(onSelect).toHaveBeenLastCalledWith('')
  })

  it('coalesces a burst of Herdr events into bounded RPC refreshes', async () => {
    vi.useFakeTimers()
    let emitEvent = () => {}
    const client = {
      listHerdrTerminals: vi.fn().mockResolvedValue([
        { address: 'term-1', name: 'researcher', state: 'running' },
      ]),
      readHerdrTerminal: vi.fn().mockResolvedValue('agent output'),
      subscribeToHerdrEvents: vi.fn((_sessionId: string, onEvent: () => void) => {
        emitEvent = onEvent
        return { close: vi.fn() }
      }),
    } as unknown as AgentAPIProxyClient

    render(
      <HerdrTerminalPanel client={client} sessionId="session-1" selectedTerminal="term-1" onSelectTerminal={vi.fn()} />,
    )
    await act(async () => { await vi.advanceTimersByTimeAsync(0) })
    expect(client.readHerdrTerminal).toHaveBeenCalledOnce()

    for (let index = 0; index < 100; index += 1) emitEvent()
    await act(async () => { await vi.advanceTimersByTimeAsync(499) })
    expect(client.listHerdrTerminals).not.toHaveBeenCalled()

    await act(async () => { await vi.advanceTimersByTimeAsync(1) })
    expect(client.listHerdrTerminals).toHaveBeenCalledOnce()
    expect(client.readHerdrTerminal).toHaveBeenCalledTimes(2)
  })
})
