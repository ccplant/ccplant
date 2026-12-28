import { describe, expect, it } from 'vitest';
import { backgroundWorkMessages, sessionEventMessage, sessionEventMessages, type ACPSessionEvent } from '../acp-session-events';

function taskEvent(id: number, kind: string, taskID: string, fields: Partial<ACPSessionEvent> = {}, replayed = false) {
  return sessionEventMessage({ sessionUpdate: kind, asyncTaskId: taskID, ...fields }, id, '', replayed)!;
}

describe('ACP task timeline', () => {
  it('folds interleaved task updates independently and keeps terminal states', () => {
    const timeline = sessionEventMessages([
      taskEvent(1, 'async_task_spawned', 'a', { name: 'Task A', state: 'queued', canStop: true }),
      taskEvent(2, 'async_task_spawned', 'b'),
      taskEvent(3, 'async_task_state_update', 'a', { state: 'running', canStop: false }),
      taskEvent(4, 'async_task_progress', 'a', { summary: 'Inspected records' }),
      taskEvent(5, 'async_task_state_update', 'a', { state: 'queued' }),
      taskEvent(6, 'async_task_state_update', 'b', { state: 'stopped' }),
      taskEvent(7, 'async_task_state_update', 'b', { state: 'running' }),
    ]);

    expect(timeline).toHaveLength(2);
    expect(timeline[0]).toMatchObject({
      id: 1, asyncTask: { id: 'a', name: 'Task A', state: 'running', canStop: false, summary: 'Inspected records' },
    });
    expect(timeline[1]).toMatchObject({ id: 2, asyncTask: { id: 'b', state: 'cancelled' } });
  });

  it('does not let historical updates replace an active lifecycle', () => {
    const timeline = sessionEventMessages([
      taskEvent(1, 'async_task_spawned', 'a', { name: 'Task A', state: 'queued' }, true),
      taskEvent(2, 'async_task_state_update', 'a', { state: 'running', canStop: true }),
      taskEvent(3, 'async_task_state_update', 'a', { state: 'failed', canStop: false }, true),
      taskEvent(4, 'async_task_spawned', 'b', { canStop: true }, true),
    ]);

    expect(timeline[0].asyncTask).toMatchObject({ name: 'Task A', state: 'running', replayed: false, canStop: true });
    expect(timeline[1].asyncTask).toMatchObject({ id: 'b', state: 'running', replayed: true });
  });

  it('folds v2 work by entity type and drops control authority on suspension', () => {
    let id = 1;
    const projected = backgroundWorkMessages([
      { sessionUpdate: 'background_work_update', workType: 'terminal', asyncTaskId: 'same', state: 'failed' },
      { sessionUpdate: 'background_work_update', workType: 'tool_call', asyncTaskId: 'same', state: 'running', canStop: true },
      { sessionUpdate: 'background_work_update', workType: 'subagent', asyncTaskId: 'child', state: 'running', stopping: true },
      { sessionUpdate: 'background_foreground_state', state: 'suspended' },
      { sessionUpdate: 'background_work_update', workType: 'tool_call', asyncTaskId: 'same', state: 'queued', canStop: true },
      { sessionUpdate: 'background_foreground_state', state: 'idle' },
    ], () => id++);
    const timeline = sessionEventMessages([
      taskEvent(0, 'async_task_spawned', 'same', { canStop: true }),
      ...projected,
    ]);
    expect(timeline.map(message => message.asyncTask)).toMatchObject([
      { id: 'same', state: 'running', canStop: true },
      { id: 'same', workType: 'terminal', state: 'failed' },
      { id: 'same', workType: 'tool_call', state: 'queued', canStop: true },
      { id: 'child', workType: 'subagent', state: 'unconfirmed', canStop: false, stopping: false },
    ]);
  });
});
