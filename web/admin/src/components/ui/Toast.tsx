import { createContext, useCallback, useContext, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import { AlertCircle, CheckCircle2, Info, X } from 'lucide-react';
import { useOptionalI18n } from '../../i18n/I18nProvider';

export type ToastTone = 'info' | 'success' | 'warning' | 'danger';

interface ToastItem {
  id: number;
  tone: ToastTone;
  message: string;
}

interface ToastContextValue {
  pushToast: (message: string, tone?: ToastTone) => void;
}

const ToastContext = createContext<ToastContextValue | null>(null);

let nextToastId = 1;

export function ToastProvider({ children }: { children: ReactNode }) {
  const i18n = useOptionalI18n();
  const closeLabel = i18n ? i18n.t('common.close') : 'Close';
  const [items, setItems] = useState<ToastItem[]>([]);

  const removeToast = useCallback((id: number) => {
    setItems((prev) => prev.filter((item) => item.id !== id));
  }, []);

  const pushToast = useCallback(
    (message: string, tone: ToastTone = 'info') => {
      const id = nextToastId++;
      setItems((prev) => [...prev.slice(-3), { id, tone, message }]);
      window.setTimeout(() => removeToast(id), 3600);
    },
    [removeToast],
  );

  const value = useMemo(() => ({ pushToast }), [pushToast]);

  return (
    <ToastContext.Provider value={value}>
      {children}
      <div
        aria-live="polite"
        className="fixed bottom-4 right-4 z-50 flex flex-col gap-2 max-w-[360px] pointer-events-none"
      >
        {items.map((item) => {
          const Icon =
            item.tone === 'success'
              ? CheckCircle2
              : item.tone === 'warning' || item.tone === 'danger'
                ? AlertCircle
                : Info;
          const toneColor =
            item.tone === 'success'
              ? 'text-[var(--success)]'
              : item.tone === 'warning'
                ? 'text-[var(--warning)]'
                : item.tone === 'danger'
                  ? 'text-[var(--danger)]'
                  : 'text-[var(--text-secondary)]';
          return (
            <div
              key={item.id}
              className="pointer-events-auto flex items-center gap-2.5 px-3.5 py-2.5 rounded-[10px] bg-[var(--bg-surface)] border border-[var(--border-default)] shadow-md text-[13px] text-[var(--text-primary)]"
            >
              <Icon size={15} strokeWidth={1.6} className={`shrink-0 ${toneColor}`} />
              <span className="flex-1 leading-snug">{item.message}</span>
              <button
                type="button"
                aria-label={closeLabel}
                onClick={() => removeToast(item.id)}
                className="inline-flex items-center justify-center w-5 h-5 rounded text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer fairy-focus-ring"
              >
                <X size={13} strokeWidth={1.6} />
              </button>
            </div>
          );
        })}
      </div>
    </ToastContext.Provider>
  );
}

export function useToast(): ToastContextValue {
  const ctx = useContext(ToastContext);
  if (!ctx) {
    throw new Error('useToast must be used within ToastProvider');
  }
  return ctx;
}
