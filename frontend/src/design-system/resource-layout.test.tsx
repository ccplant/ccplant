import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { FilterOption, ResourcePageActions, ResourcePageLayout, ResourcePageMain, ResourceSidebar } from './resource-layout'

describe('resource page layout', () => {
  it('uses one shared shell for sidebar, actions, and content', () => {
    render(
      <ResourcePageLayout sidebar={<ResourceSidebar open={false} onClose={() => {}} title="Filters"><FilterOption title="Active" selected onClick={() => {}} /></ResourceSidebar>}>
        <ResourcePageMain><ResourcePageActions><button>更新</button><button>新規作成</button></ResourcePageActions></ResourcePageMain>
      </ResourcePageLayout>,
    )

    expect(screen.getByRole('complementary', { name: 'Filters' })).toHaveClass('cc-resource-sidebar')
    expect(screen.getByRole('group', { name: 'ページ操作' })).toHaveTextContent('更新新規作成')
    expect(screen.getByRole('button', { name: 'Active' })).toHaveAttribute('data-selected', 'true')
  })

  it('closes an open mobile sidebar with Escape or its backdrop', () => {
    const onClose = vi.fn()
    render(<ResourceSidebar open onClose={onClose} title="Filters"><p>Content</p></ResourceSidebar>)

    fireEvent.keyDown(document, { key: 'Escape' })
    fireEvent.click(screen.getAllByRole('button', { name: 'サイドバーを閉じる' })[1])

    expect(onClose).toHaveBeenCalledTimes(2)
  })
})
