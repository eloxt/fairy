import { useEffect, useLayoutEffect, useRef } from 'react';
import { ObsidianLogo } from '../components/ui/ObsidianLogo';
import { useI18n } from '../i18n/I18nProvider';
import { useAuth } from './AuthProvider';

export function extractSsoCodeFromHash(hash: string): string {
  const cleaned = hash.startsWith('#') ? hash.slice(1) : hash;
  if (!cleaned) {
    return '';
  }
  const params = new URLSearchParams(cleaned);
  return (params.get('code') ?? '').trim();
}

export function SsoCallbackPage({
  onSuccess,
  onExpired,
}: {
  onSuccess: () => void;
  onExpired: () => void;
}) {
  const { completeSsoExchange, markSsoExpired } = useAuth();
  const { t } = useI18n();

  // Capture #code synchronously before scrubbing the browser URL on first mount frame.
  const capturedCodeRef = useRef<string | null>(null);
  if (capturedCodeRef.current === null) {
    capturedCodeRef.current = extractSsoCodeFromHash(window.location.hash);
  }

  // First-frame scrub: erase #code from address bar & history before paint.
  useLayoutEffect(() => {
    if (window.location.hash || window.location.pathname === '/admin/sso') {
      window.history.replaceState(null, '', '/admin/');
    }
  }, []);

  useEffect(() => {
    let active = true;
    const code = capturedCodeRef.current ?? '';
    if (!code) {
      markSsoExpired();
      onExpired();
      return;
    }

    void (async () => {
      const ok = await completeSsoExchange(code);
      if (!active) return;
      if (ok) {
        onSuccess();
      } else {
        onExpired();
      }
    })();

    return () => {
      active = false;
    };
  }, [completeSsoExchange, markSsoExpired, onExpired, onSuccess]);

  return (
    <main className="min-h-full flex flex-col items-center justify-center bg-[var(--bg-canvas)] px-5">
      <div className="flex flex-col items-center gap-4">
        <ObsidianLogo size={40} />
        <div className="flex items-center gap-2.5 text-[13.5px] text-[var(--text-secondary)]">
          <span
            aria-hidden="true"
            className="inline-block w-4 h-4 rounded-full border-[1.5px] border-[var(--border-default)] border-t-[var(--text-primary)] fairy-spinner"
          />
          <span>{t('auth.ssoSigningIn')}</span>
        </div>
      </div>
    </main>
  );
}
