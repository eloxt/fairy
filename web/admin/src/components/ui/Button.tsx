import type { ButtonHTMLAttributes, ReactNode } from 'react';

export type ButtonVariant = 'primary' | 'secondary' | 'ghost' | 'danger';
export type ButtonSize = 'default' | 'lg' | 'icon';

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant;
  size?: ButtonSize;
  loading?: boolean;
  children?: ReactNode;
}

const VARIANT_CLASSES: Record<ButtonVariant, string> = {
  primary:
    'bg-[var(--accent-bg)] text-[var(--accent-fg)] border border-transparent hover:opacity-90 active:opacity-80',
  secondary:
    'bg-[var(--bg-surface)] text-[var(--text-primary)] border border-[var(--border-default)] hover:bg-[var(--ink-hover)]',
  ghost:
    'bg-transparent text-[var(--text-secondary)] border border-transparent hover:bg-[var(--ink-hover)] hover:text-[var(--text-primary)]',
  danger:
    'bg-[var(--danger)] text-white border border-transparent hover:opacity-90 active:opacity-80',
};

const SIZE_CLASSES: Record<ButtonSize, string> = {
  default: 'h-9 md:h-8 px-3 text-[13px] rounded-[7px]',
  lg: 'h-[38px] px-4 text-[13.5px] rounded-[8px]',
  icon: 'h-8 w-8 p-0 rounded-[7px]',
};

export function Button({
  variant = 'secondary',
  size = 'default',
  loading = false,
  disabled,
  className = '',
  type = 'button',
  children,
  ...rest
}: ButtonProps) {
  return (
    <button
      type={type}
      disabled={disabled || loading}
      className={[
        'inline-flex items-center justify-center gap-1.5 font-medium select-none transition-colors cursor-pointer',
        'disabled:opacity-45 disabled:cursor-not-allowed',
        'fairy-focus-ring',
        VARIANT_CLASSES[variant],
        SIZE_CLASSES[size],
        className,
      ].join(' ')}
      {...rest}
    >
      {loading && (
        <span
          aria-hidden="true"
          className="inline-block w-3.5 h-3.5 rounded-full border-[1.5px] border-current border-t-transparent fairy-spinner"
        />
      )}
      {children}
    </button>
  );
}
