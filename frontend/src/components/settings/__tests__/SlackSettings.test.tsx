import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { SlackSettings } from '../SlackSettings'

const props = {
  slackUserId: 'U12345',
  notificationChannels: ['slack'],
  onSlackUserIdChange: vi.fn(),
  onChannelsChange: vi.fn(),
}

describe('SlackSettings identity challenge', () => {
  it('does not show the challenge outside personal settings', () => {
    render(<SlackSettings {...props} />)

    expect(screen.queryByRole('button', { name: 'DM で確認コードを送る' })).not.toBeInTheDocument()
  })

  it('shows the challenge action in personal settings', () => {
    render(<SlackSettings {...props} challengeScopeId="user-1" />)

    expect(screen.getByRole('button', { name: 'DM で確認コードを送る' })).toBeInTheDocument()
  })
})
