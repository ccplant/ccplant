import { describe, expect, it } from 'vitest';
import { sessionEventMessage, sessionEventMessages, type ACPSessionEvent } from '../acp-session-events';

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
});
