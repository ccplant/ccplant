import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import AuditEventsPage from '../page'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

it('requires confirmation for destructive changes and sends the observed version', async () => {
  const confirm = vi.spyOn(window, 'confirm').mockReturnValueOnce(false).mockReturnValueOnce(true)
  const writes: unknown[] = []
  vi.stubGlobal('fetch', async (path: string, options: RequestInit) => {
    if (options.method === 'PUT') {
      writes.push(JSON.parse(String(options.body)))
      return Response.json({ days: 7, version: '2' })
    }
    return Response.json(path.endsWith('/retention') ? { days: 0, version: '1' } : { events: [] })
  })
  render(<AuditEventsPage />)
  const input = await screen.findByLabelText('監査ログの保持日数')
  fireEvent.change(input, { target: { value: '7' } })
  const save = screen.getByRole('button', { name: '保持期間を保存' })
  fireEvent.click(save)
  expect(confirm).toHaveBeenCalledOnce()
  expect(writes).toEqual([])
  fireEvent.click(save)
  await screen.findByText('保持期間を保存しました。')
  expect(writes).toEqual([{ days: 7, version: '1' }])
  expect(save).toBeDisabled()
})

it('does not expose policy controls when only the list is authorized', async () => {
  vi.stubGlobal('fetch', async (path: string) => path.endsWith('/retention')
    ? new Response(null, { status: 403 })
    : Response.json({ events: [] }))
  render(<AuditEventsPage />)
  await screen.findByText('このページに監査ログはありません')
  await waitFor(() => expect(screen.queryByLabelText('監査ログの保持日数')).toBeNull())
})
