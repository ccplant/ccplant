'use client'

import { useEffect, type ReactNode } from 'react'

function classes(...values: Array<string | false | null | undefined>) {
  return values.filter(Boolean).join(' ')
}

export function ResourcePageLayout({ sidebar, children, className }: { sidebar: ReactNode; children: ReactNode; className?: string }) {
  return <div className={classes('cc-resource-layout', className)}>{sidebar}{children}</div>
}

export function ResourcePageMain({ children, className }: { children: ReactNode; className?: string }) {
  return <section className={classes('cc-resource-main', className)}>{children}</section>
}

export function ResourceSidebar({
  open,
  onClose,
  navigation,
  title,
  actions,
  children,
  className,
}: {
  open: boolean
  onClose: () => void
  navigation?: ReactNode
  title?: ReactNode
  actions?: ReactNode
  children: ReactNode
  className?: string
}) {
  useEffect(() => {
    if (!open) return
    const closeOnEscape = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose()
    }
    document.addEventListener('keydown', closeOnEscape)
    return () => document.removeEventListener('keydown', closeOnEscape)
  }, [onClose, open])

  return <>
    <aside className={classes('cc-resource-sidebar', className)} data-open={open || undefined} aria-label={typeof title === 'string' ? title : 'リソースナビゲーション'}>
      {navigation && <div className="cc-resource-sidebar__navigation">{navigation}</div>}
      <div className="cc-resource-sidebar__body">
        <div className="cc-resource-sidebar__header">
          {title && <h2 className="cc-resource-sidebar__title">{title}</h2>}
          <div className="cc-resource-sidebar__header-actions">
            {actions}
            <button type="button" onClick={onClose} className="cc-resource-sidebar__close" aria-label="サイドバーを閉じる">
              <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6 6 18" /></svg>
            </button>
          </div>
        </div>
        {children}
      </div>
    </aside>
    {open && <button type="button" className="cc-resource-sidebar__backdrop" onClick={onClose} aria-label="サイドバーを閉じる" />}
  </>
}

export function ResourcePageActions({ children, className, label = 'ページ操作' }: { children: ReactNode; className?: string; label?: string }) {
  return <div className={classes('cc-resource-page-actions', className)} role="group" aria-label={label}>{children}</div>
}

export function FilterOption({
  selected,
  title,
  description,
  onClick,
}: {
  selected?: boolean
  title: ReactNode
  description?: ReactNode
  onClick: () => void
}) {
  return <button type="button" className="cc-filter-option" data-selected={selected || undefined} onClick={onClick}>
    <span className="cc-filter-option__title">{title}</span>
    {description && <span className="cc-filter-option__description">{description}</span>}
  </button>
}
