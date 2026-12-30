import { forwardRef } from 'react';
import type { SelectHTMLAttributes } from 'react';
import { ChevronDown } from 'lucide-react';

export interface SelectProps extends SelectHTMLAttributes<HTMLSelectElement> {
  error?: boolean;
}

export const Select = forwardRef<HTMLSelectElement, SelectProps>(function Select(
  { error = false, className = '', children, ...rest },
  ref,
) {
  return (
    <div className="relative flex items-center w-full">
      <select
        ref={ref}
        className={[
          'w-full h-[38px] md:h-[34px] pl-3 pr-8 text-[13.5px] appearance-none fairy-input cursor-pointer',
          'disabled:opacity-50 disabled:cursor-not-allowed',
          error ? 'border-[var(--danger)]' : '',
          className,
        ].join(' ')}
        {...rest}
      >
        {children}
      </select>
      <ChevronDown
        size={14}
        strokeWidth={1.6}
        aria-hidden="true"
        className="pointer-events-none absolute right-2.5 text-[var(--text-muted)]"
      />
    </div>
  );
});
