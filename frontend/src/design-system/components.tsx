import type { HTMLAttributes, ReactNode } from 'react'

export type StatusTone = 'neutral' | 'info' | 'success' | 'warning' | 'danger'
export type ActionVariant = 'primary' | 'secondary' | 'quiet' | 'danger'

function classes(...values: Array<string | false | null | undefined>) {
  return values.filter(Boolean).join(' ')
}

export function PageIntro({ title, description, children, className }: { title: ReactNode; description?: ReactNode; children?: ReactNode; className?: string }) {
  return <header className={classes('cc-page-intro', className)} data-has-actions={children ? 'true' : undefined}><div className="cc-page-intro__copy"><h1 className="cc-page-intro__title">{title}</h1>{description && <p className="cc-page-intro__description">{description}</p>}</div>{children && <div className="cc-page-intro__actions">{children}</div>}</header>
}

export function ResourceList({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div className={classes('cc-resource-list', className)} {...props} />
}

export function ResourceRow({ actions, selected, interactive, className, children, ...props }: HTMLAttributes<HTMLElement> & { actions?: ReactNode; selected?: boolean; interactive?: boolean }) {
  return <article className={classes('cc-resource-row', className)} data-selected={selected || undefined} data-interactive={interactive || undefined} {...props}><div className="cc-resource-row__content">{children}</div>{actions && <div className="cc-resource-row__actions">{actions}</div>}</article>
}

export function StatusPill({ tone = 'neutral', progress = false, className, children, ...props }: HTMLAttributes<HTMLSpanElement> & { tone?: StatusTone; progress?: boolean }) {
  return <span className={classes('cc-status', className)} data-tone={tone} data-progress={progress || undefined} {...props}>{children}</span>
}

export function Tag({ className, ...props }: HTMLAttributes<HTMLSpanElement>) {
  return <span className={classes('cc-tag', className)} {...props} />
}

export function Alert({ tone = 'info', className, ...props }: HTMLAttributes<HTMLDivElement> & { tone?: Exclude<StatusTone, 'neutral' | 'info'> | 'info' }) {
  return <div role="alert" className={classes('cc-alert', className)} data-tone={tone} {...props} />
}

export function EmptyState({ title, description, icon, children, className }: { title: ReactNode; description?: ReactNode; icon?: ReactNode; children?: ReactNode; className?: string }) {
  return <section className={classes('cc-empty', className)}>{icon && <div className="cc-empty__icon">{icon}</div>}<h2 className="cc-empty__title">{title}</h2>{description && <p className="cc-empty__description">{description}</p>}{children}</section>
}

export function actionClass(variant: ActionVariant = 'secondary', className?: string) {
  return classes('cc-action', `cc-action--${variant}`, className)
}
