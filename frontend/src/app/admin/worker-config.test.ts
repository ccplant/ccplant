import { expect, it } from 'vitest'
import { getAdminSection } from './config'

it('limits worker settings to schedule and inventory tuning', () => {
  const workers = getAdminSection('workers')
  expect(workers?.fields.map(({ path }) => path).sort()).toEqual([
    'schedule.check_interval',
    'schedule.enabled',
    'stock.check_interval',
    'stock.docker_enabled',
    'stock.enabled',
    'stock.target_count',
  ])
  expect(workers?.fields.some(({ type }) => type === 'secret')).toBe(false)
})
