import type { ReactNode } from 'react';

export function Card({
  children,
  className = '',
}: {
  children: ReactNode;
  className?: string;
}) {
  return (
    <div
      className={[
        'bg-[var(--bg-surface)] border border-[var(--border-default)] rounded-[12px] overflow-hidden',
        className,
      ].join(' ')}
    >
      {children}
    </div>
  );
}

export function CardSection({
  title,
  action,
  children,
  className = '',
}: {
  title?: string;
  action?: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  return (
    <section className={['space-y-2.5', className].join(' ')}>
      {(title || action) && (
        <div className="flex items-center justify-between gap-2 px-0.5">
          {title && (
            <h2 className="text-[13px] font-semibold tracking-[-0.01em] text-[var(--text-secondary)]">
              {title}
            </h2>
          )}
          {action}
        </div>
      )}
      <Card>{children}</Card>
    </section>
  );
}

export function CardRow({
  children,
  className = '',
}: {
  children: ReactNode;
  className?: string;
}) {
  return (
    <div
      className={[
        'px-4 py-3 border-b border-[var(--border-subtle)] last:border-b-0',
        className,
      ].join(' ')}
    >
      {children}
    </div>
  );
}
