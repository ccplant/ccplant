import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { SlackSettings } from '../SlackSettings'

const props = {
  slackUserId: 'U12345',
  notificationChannels: ['slack'],
  onSlackUserIdChange: vi.fn(),
  onChannelsChange: vi.fn(),
}

describe('SlackSettings notifications', () => {
  it('keeps identity linking out of notification settings', () => {
    render(<SlackSettings {...props} />)

    expect(screen.getByText('Slack DM')).toBeInTheDocument()
    expect(screen.queryByText(/本人確認/)).not.toBeInTheDocument()
  })
})
