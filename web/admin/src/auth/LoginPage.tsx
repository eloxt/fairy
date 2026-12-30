import { useState } from 'react';
import type { FormEvent } from 'react';
import { AlertCircle, Eye, EyeOff, Monitor, Moon, Sun } from 'lucide-react';
import { Button } from '../components/ui/Button';
import { Input } from '../components/ui/Input';
import { ObsidianLogo } from '../components/ui/ObsidianLogo';
import { useI18n } from '../i18n/I18nProvider';
import { useTheme } from '../theme/ThemeProvider';
import type { ThemeMode } from '../theme/ThemeProvider';
import { useAuth } from './AuthProvider';

export function LoginPage({ onSuccess }: { onSuccess: () => void }) {
  const { signIn, ssoExpiredNotice } = useAuth();
  const { t, language, setLanguage } = useI18n();
  const { mode, setMode } = useTheme();

  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [errorMessage, setErrorMessage] = useState<string | null>(null);

  const mapAuthError = (errorCode: string, status: number): string => {
    switch (errorCode) {
      case 'ERR_FORBIDDEN':
        return t('auth.adminRequired');
      case 'ERR_INVALID_CREDENTIALS':
        return t('auth.invalidCredentials');
      case 'ERR_ACCOUNT_DISABLED':
        return t('auth.accountDisabled');
      case 'ERR_ACCOUNT_PENDING':
        return t('auth.accountPending');
      case 'ERR_ACCOUNT_REJECTED':
        return t('auth.accountRejected');
      case 'ERR_RATE_LIMITED':
        return t('auth.rateLimited');
      case 'ERR_NETWORK':
        return t('auth.networkError');
      default:
        return status === 401 ? t('auth.invalidCredentials') : t('auth.networkError');
    }
  };

  const handleSubmit = async (event: FormEvent) => {
    event.preventDefault();
    if (!email.trim() || !password) {
      setErrorMessage(t('auth.validationMissing'));
      return;
    }
    setSubmitting(true);
    setErrorMessage(null);
    const result = await signIn(email.trim(), password);
    setSubmitting(false);
    if (result.ok) {
      onSuccess();
      return;
    }
    setErrorMessage(mapAuthError(result.errorCode, result.status));
  };

  const themeChoices: { value: ThemeMode; label: string; icon: typeof Monitor }[] = [
    { value: 'system', label: t('theme.system'), icon: Monitor },
    { value: 'light', label: t('theme.light'), icon: Sun },
    { value: 'dark', label: t('theme.dark'), icon: Moon },
  ];

  return (
    <main className="min-h-full flex flex-col items-center justify-center bg-[var(--bg-canvas)] px-5 py-10">
      <div className="w-full max-w-[340px] flex flex-col items-center">
        <ObsidianLogo size={56} className="mb-4 shadow-xs" />

        <h1 className="text-[20px] font-semibold tracking-[-0.02em] text-[var(--text-primary)] mb-6 text-center">
          {t('appTitle')}
        </h1>

        {ssoExpiredNotice && (
          <div
            role="status"
            className="w-full mb-4 flex items-start gap-2 rounded-[8px] px-3 py-2.5 text-[12.5px] leading-relaxed border border-[var(--warning)]/35 bg-[var(--warning)]/10 text-[var(--warning)]"
          >
            <AlertCircle size={15} strokeWidth={1.6} className="shrink-0 mt-0.5" />
            <span>{t('auth.ssoExpired')}</span>
          </div>
        )}

        <form onSubmit={handleSubmit} className="w-full space-y-3" noValidate>
          <div className="space-y-1.5">
            <label
              htmlFor="admin-login-email"
              className="block text-[12.5px] font-medium text-[var(--text-secondary)]"
            >
              {t('auth.email')}
            </label>
            <Input
              id="admin-login-email"
              type="email"
              autoComplete="username"
              autoFocus
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              placeholder={t('auth.emailPlaceholder')}
              disabled={submitting}
            />
          </div>

          <div className="space-y-1.5">
            <label
              htmlFor="admin-login-password"
              className="block text-[12.5px] font-medium text-[var(--text-secondary)]"
            >
              {t('auth.password')}
            </label>
            <Input
              id="admin-login-password"
              type={showPassword ? 'text' : 'password'}
              autoComplete="current-password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder={t('auth.passwordPlaceholder')}
              disabled={submitting}
              rightAdornment={
                <button
                  type="button"
                  aria-label={showPassword ? t('auth.hidePassword') : t('auth.showPassword')}
                  onClick={() => setShowPassword((prev) => !prev)}
                  className="inline-flex items-center justify-center w-7 h-7 rounded-[6px] text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--ink-hover)] cursor-pointer fairy-focus-ring"
                >
                  {showPassword ? (
                    <EyeOff size={16} strokeWidth={1.6} />
                  ) : (
                    <Eye size={16} strokeWidth={1.6} />
                  )}
                </button>
              }
            />
          </div>

          {errorMessage && (
            <div
              role="alert"
              className="flex items-start gap-2 rounded-[8px] px-3 py-2 text-[12.5px] leading-relaxed border border-[var(--danger)]/35 bg-[var(--danger)]/10 text-[var(--danger)]"
            >
              <AlertCircle size={15} strokeWidth={1.6} className="shrink-0 mt-0.5" />
              <span>{errorMessage}</span>
            </div>
          )}

          <div className="pt-1.5">
            <Button
              type="submit"
              variant="primary"
              size="lg"
              loading={submitting}
              className="w-full"
            >
              {submitting ? t('auth.signingIn') : t('auth.signIn')}
            </Button>
          </div>
        </form>

        <footer className="w-full mt-8 pt-4 border-t border-[var(--border-subtle)] flex items-center justify-between gap-2 text-[12px] text-[var(--text-muted)]">
          <div className="inline-flex items-center gap-0.5 p-0.5 rounded-[7px] bg-[var(--bg-well)] border border-[var(--border-subtle)]">
            {themeChoices.map(({ value, label, icon: Icon }) => {
              const active = mode === value;
              return (
                <button
                  key={value}
                  type="button"
                  aria-label={label}
                  aria-pressed={active}
                  title={label}
                  onClick={() => setMode(value)}
                  className={[
                    'inline-flex items-center justify-center w-6 h-6 rounded-[5px] cursor-pointer transition-colors fairy-focus-ring',
                    active
                      ? 'bg-[var(--bg-surface)] text-[var(--text-primary)] shadow-2xs'
                      : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                  ].join(' ')}
                >
                  <Icon size={13} strokeWidth={1.6} />
                </button>
              );
            })}
          </div>

          <div className="inline-flex items-center gap-1">
            <button
              type="button"
              onClick={() => setLanguage('zh-CN')}
              className={[
                'px-1.5 py-0.5 rounded-[5px] cursor-pointer transition-colors fairy-focus-ring',
                language === 'zh-CN'
                  ? 'text-[var(--text-primary)] font-medium bg-[var(--ink-selected)]'
                  : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]',
              ].join(' ')}
            >
              {t('lang.zh')}
            </button>
            <span aria-hidden="true">/</span>
            <button
              type="button"
              onClick={() => setLanguage('en')}
              className={[
                'px-1.5 py-0.5 rounded-[5px] cursor-pointer transition-colors fairy-focus-ring',
                language === 'en'
                  ? 'text-[var(--text-primary)] font-medium bg-[var(--ink-selected)]'
                  : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]',
              ].join(' ')}
            >
              {t('lang.en')}
            </button>
          </div>
        </footer>
      </div>
    </main>
  );
}
