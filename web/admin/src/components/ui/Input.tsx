import { forwardRef } from 'react';
import type { InputHTMLAttributes, ReactNode } from 'react';

export interface InputProps extends InputHTMLAttributes<HTMLInputElement> {
  mono?: boolean;
  rightAdornment?: ReactNode;
  error?: boolean;
}

export const Input = forwardRef<HTMLInputElement, InputProps>(function Input(
  { mono = false, rightAdornment, error = false, className = '', ...rest },
  ref,
) {
  return (
    <div className="relative flex items-center w-full">
      <input
        ref={ref}
        className={[
          'w-full h-[38px] md:h-[34px] px-3 text-[13.5px] fairy-input',
          mono ? 'font-mono-code text-[12.5px]' : '',
          rightAdornment ? 'pr-9' : '',
          error ? 'border-[var(--danger)]' : '',
          className,
        ].join(' ')}
        {...rest}
      />
      {rightAdornment && (
        <div className="absolute right-1.5 flex items-center justify-center">
          {rightAdornment}
        </div>
      )}
    </div>
  );
});
