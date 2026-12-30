export interface SwitchProps {
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  ariaLabel: string;
  id?: string;
}

/**
 * Pure monochrome capsule switch (34x20px).
 * Checked state uses --accent-bg track with --accent-fg thumb (zero white-on-white in dark mode).
 */
export function Switch({ checked, onChange, disabled = false, ariaLabel, id }: SwitchProps) {
  return (
    <button
      id={id}
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={ariaLabel}
      disabled={disabled}
      onClick={() => {
        if (!disabled) {
          onChange(!checked);
        }
      }}
      className={[
        'relative inline-flex shrink-0 items-center w-[34px] h-[20px] rounded-full p-[2px]',
        'transition-colors duration-150 cursor-pointer fairy-focus-ring',
        'disabled:opacity-45 disabled:cursor-not-allowed',
        checked
          ? 'bg-[var(--accent-bg)]'
          : 'bg-[var(--border-default)]',
      ].join(' ')}
    >
      <span
        aria-hidden="true"
        className={[
          'block w-[16px] h-[16px] rounded-full shadow-xs transition-transform duration-150',
          checked
            ? 'translate-x-[14px] bg-[var(--accent-fg)]'
            : 'translate-x-0 bg-[var(--bg-surface)]',
        ].join(' ')}
      />
    </button>
  );
}
