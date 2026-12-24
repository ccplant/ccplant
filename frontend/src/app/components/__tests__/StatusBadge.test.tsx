import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import StatusBadge from '../StatusBadge'

describe('StatusBadge', () => {
  it('renders suspended sessions with the neutral lifecycle tone', () => {
    render(<StatusBadge status="suspended" />)

    const badge = screen.getByText('Suspended').closest('span')
    expect(badge).toHaveClass('cc-status')
    expect(badge).toHaveAttribute('data-tone', 'neutral')
  })

  it.each([
    ['terminating', '削除中'],
    ['terminated', '削除済み'],
  ] as const)('renders %s as a non-error lifecycle state', (status, label) => {
    render(<StatusBadge status={status} />)
    expect(screen.getByText(label)).toBeInTheDocument()
  })

  it.each([
    ['active', 'Active', 'success'],
    ['starting', '起動中', 'info'],
    ['error', 'Error', 'danger'],
    ['timeout', 'Timeout', 'warning'],
  ] as const)('maps %s to the %s semantic tone', (status, label, tone) => {
    render(<StatusBadge status={status} />)
    expect(screen.getByText(label)).toHaveAttribute('data-tone', tone)
  })
})
