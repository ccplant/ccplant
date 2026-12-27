import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import type { SessionMessage } from '@/types/agentapi';
import { sessionEventMessage } from '@/lib/acp-session-events';
import { ACPSubagentTree } from '../ACPSubagentTree';

describe('ACPSubagentTree', () => {
  it('routes child cancellation and preserves sibling tools with the same ID', async () => {
    const events: SessionMessage[] = [];
    function add(sessionId: string, update: NonNullable<SessionMessage['subagent']>['update']) {
      const message = sessionEventMessage({
        sessionUpdate: '_ccplant_subagent_event',
        subagent: { sessionId, update },
      }, events.length, '');
      if (!message) throw new Error('Subagent event was dropped');
      events.push(message);
    }

    for (const id of ['child', 'sibling']) {
      add('root', {
        sessionUpdate: 'subagent_update',
        sessionId: id,
        state: { state: 'running' },
        capabilities: id === 'child' ? { cancel: {} } : {},
      });
      add(id, { sessionUpdate: 'tool_call', toolCallId: 'shared', title: 'Run check', status: 'in_progress' });
    }
    const cancel = vi.fn().mockResolvedValue(undefined);
    const { rerender } = render(<ACPSubagentTree messages={[...events]} root="root" connected onCancel={cancel} />);
    await act(async () => { fireEvent.click(screen.getByRole('button', { name: '停止' })); });
    expect(cancel).toHaveBeenCalledWith('child');

    add('root', { sessionUpdate: 'subagent_update', sessionId: 'child', state: { state: 'idle', stopReason: 'cancelled' } });
    rerender(<ACPSubagentTree messages={[...events]} root="root" connected onCancel={cancel} />);
    const [child, sibling] = screen.getAllByRole('listitem');
    expect(within(child).getByText('Run check · cancelled')).toBeInTheDocument();
    expect(within(sibling).getByText('Run check · in_progress')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: '停止' })).not.toBeInTheDocument();
  });
});
