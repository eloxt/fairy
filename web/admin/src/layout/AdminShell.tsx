import { useEffect, useRef } from 'react';
import type { ReactNode } from 'react';
import {
  BarChart3,
  BookOpen,
  Cpu,
  LogOut,
  Monitor,
  Moon,
  Plug,
  SlidersHorizontal,
  Sun,
  Users,
} from 'lucide-react';
import type { UserDTO } from '../api/types';
import { ObsidianLogo } from '../components/ui/ObsidianLogo';
import { useI18n } from '../i18n/I18nProvider';
import type { MessageKey } from '../i18n/messages';
import type { AdminTabId } from '../router/useAdminRouter';
import { useTheme } from '../theme/ThemeProvider';

interface NavTabDef {
  id: AdminTabId;
  labelKey: MessageKey;
  icon: typeof Cpu;
  maxWidthClass: string;
}

export const ADMIN_TABS: readonly NavTabDef[] = [
  { id: 'models', labelKey: 'nav.models', icon: Cpu, maxWidthClass: 'max-w-[720px]' },
  { id: 'connections', labelKey: 'nav.connections', icon: Plug, maxWidthClass: 'max-w-[840px]' },
  { id: 'skills', labelKey: 'nav.skills', icon: BookOpen, maxWidthClass: 'max-w-[840px]' },
  { id: 'users', labelKey: 'nav.users', icon: Users, maxWidthClass: 'max-w-[840px]' },
  { id: 'system', labelKey: 'nav.system', icon: SlidersHorizontal, maxWidthClass: 'max-w-[720px]' },
  { id: 'usage', labelKey: 'nav.usage', icon: BarChart3, maxWidthClass: 'max-w-[840px]' },
] as const;

export interface AdminShellProps {
  activeTab: AdminTabId;
  onSelectTab: (tab: AdminTabId) => void;
  user: UserDTO;
  pendingUsersCount: number;
  onSignOut: () => void;
  headerAction?: ReactNode;
  children: ReactNode;
}

export function AdminShell({
  activeTab,
  onSelectTab,
  user,
  pendingUsersCount,
  onSignOut,
  headerAction,
  children,
}: AdminShellProps) {
  const { t, toggleLanguage } = useI18n();
  const { mode, cycleMode } = useTheme();
  const mobileTabRefs = useRef<Partial<Record<AdminTabId, HTMLButtonElement | null>>>({});

  const activeDef = ADMIN_TABS.find((tab) => tab.id === activeTab) ?? ADMIN_TABS[0]!;
  const ThemeIcon = mode === 'dark' ? Moon : mode === 'light' ? Sun : Monitor;
  const themeTitle =
    mode === 'dark' ? t('theme.dark') : mode === 'light' ? t('theme.light') : t('theme.system');

  useEffect(() => {
    const el = mobileTabRefs.current[activeTab];
    if (el && typeof el.scrollIntoView === 'function') {
      el.scrollIntoView({ inline: 'center', behavior: 'smooth', block: 'nearest' });
    }
  }, [activeTab]);

  const initials = (user.nickname || user.email || 'A').trim().slice(0, 1).toUpperCase();

  return (
    <div className="min-h-full md:h-full flex flex-col md:flex-row bg-[var(--bg-canvas)] text-[var(--text-primary)]">
      {/* Desktop Left Sidebar (208px fixed) */}
      <aside className="hidden md:flex md:flex-col md:w-[208px] md:shrink-0 md:h-full bg-[var(--bg-sidebar)] border-r border-[var(--border-default)]">
        <div className="h-[56px] px-4 flex items-center gap-2 shrink-0">
          <ObsidianLogo size={24} />
          <span className="text-[14.5px] font-semibold tracking-[-0.015em] text-[var(--text-primary)]">
            {t('appName')}
          </span>
          <span className="text-[11px] font-medium px-1.5 py-0.5 rounded-[5px] bg-[var(--bg-well)] text-[var(--text-secondary)] border border-[var(--border-subtle)]">
            {t('adminBadge')}
          </span>
        </div>

        <nav aria-label={t('appTitle')} className="flex-1 px-2.5 py-1 space-y-0.5 overflow-y-auto">
          {ADMIN_TABS.map(({ id, labelKey, icon: Icon }) => {
            const selected = id === activeTab;
            return (
              <button
                key={id}
                type="button"
                aria-current={selected ? 'page' : undefined}
                onClick={() => onSelectTab(id)}
                className={[
                  'w-full h-[36px] px-2.5 rounded-[8px] flex items-center gap-2.5 text-[13.5px] font-medium whitespace-nowrap transition-colors cursor-pointer fairy-focus-ring',
                  selected
                    ? 'bg-[var(--ink-selected)] text-[var(--text-primary)]'
                    : 'text-[var(--text-secondary)] hover:bg-[var(--ink-hover)] hover:text-[var(--text-primary)]',
                ].join(' ')}
              >
                <Icon size={16} strokeWidth={1.6} className="shrink-0" />
                <span className="flex-1 text-left truncate">{t(labelKey)}</span>
                {id === 'users' && pendingUsersCount > 0 && (
                  <span
                    className="inline-flex items-center gap-1 text-[11px] font-medium text-[var(--warning)] tnum"
                    aria-label={`${pendingUsersCount} ${t('common.pendingCount')}`}
                  >
                    <span className="w-[7px] h-[7px] rounded-full bg-[var(--warning)]" />
                    <span>{pendingUsersCount}</span>
                  </span>
                )}
              </button>
            );
          })}
        </nav>

        <div className="px-3 py-3 border-t border-[var(--border-subtle)] space-y-2.5 shrink-0">
          <div className="flex items-center justify-between gap-1.5">
            <button
              type="button"
              onClick={cycleMode}
              aria-label={`${t('theme.label')}: ${themeTitle}`}
              title={`${t('theme.label')}: ${themeTitle}`}
              className="inline-flex items-center gap-1.5 h-7 px-2 rounded-[6px] text-[12px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--ink-hover)] cursor-pointer fairy-focus-ring"
            >
              <ThemeIcon size={14} strokeWidth={1.6} />
              <span>{themeTitle}</span>
            </button>

            <button
              type="button"
              onClick={toggleLanguage}
              aria-label={t('lang.switchAria')}
              className="inline-flex items-center justify-center h-7 px-2 rounded-[6px] text-[12px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--ink-hover)] cursor-pointer fairy-focus-ring"
            >
              {t('lang.shortSwitch')}
            </button>
          </div>

          <div className="flex items-center gap-2 pt-1">
            <div className="w-7 h-7 rounded-full bg-[var(--bg-well)] border border-[var(--border-default)] flex items-center justify-center text-[11.5px] font-semibold text-[var(--text-primary)] shrink-0">
              {initials}
            </div>
            <div className="min-w-0 flex-1">
              <div className="text-[12.5px] font-medium text-[var(--text-primary)] truncate leading-tight">
                {user.nickname || user.email}
              </div>
              <div className="text-[11px] text-[var(--text-muted)] truncate leading-tight mt-0.5">
                {user.email}
              </div>
            </div>
            <button
              type="button"
              onClick={onSignOut}
              aria-label={t('auth.signOut')}
              title={t('auth.signOut')}
              className="inline-flex items-center justify-center w-7 h-7 rounded-[6px] text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--ink-hover)] cursor-pointer shrink-0 fairy-focus-ring"
            >
              <LogOut size={15} strokeWidth={1.6} />
            </button>
          </div>
        </div>
      </aside>

      {/* Mobile Compact Header (< 768px) */}
      <header className="md:hidden h-[52px] px-4 bg-[var(--bg-sidebar)] flex items-center justify-between gap-2 shrink-0">
        <div className="flex items-center gap-2">
          <ObsidianLogo size={24} />
          <span className="text-[14.5px] font-semibold tracking-[-0.015em] text-[var(--text-primary)]">
            {t('appName')}
          </span>
          <span className="text-[11px] font-medium px-1.5 py-0.5 rounded-[5px] bg-[var(--bg-well)] text-[var(--text-secondary)] border border-[var(--border-subtle)]">
            {t('adminBadge')}
          </span>
        </div>

        <div className="flex items-center gap-1">
          <button
            type="button"
            onClick={cycleMode}
            aria-label={`${t('theme.label')}: ${themeTitle}`}
            className="inline-flex items-center justify-center w-8 h-8 rounded-[7px] text-[var(--text-secondary)] hover:bg-[var(--ink-hover)] cursor-pointer fairy-focus-ring"
          >
            <ThemeIcon size={16} strokeWidth={1.6} />
          </button>
          <button
            type="button"
            onClick={toggleLanguage}
            aria-label={t('lang.switchAria')}
            className="inline-flex items-center justify-center h-8 px-2 rounded-[7px] text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--ink-hover)] cursor-pointer fairy-focus-ring"
          >
            {t('lang.shortSwitch')}
          </button>
          <button
            type="button"
            onClick={onSignOut}
            aria-label={t('auth.signOut')}
            className="inline-flex items-center justify-center w-8 h-8 rounded-[7px] text-[var(--text-secondary)] hover:bg-[var(--ink-hover)] cursor-pointer fairy-focus-ring"
          >
            <LogOut size={16} strokeWidth={1.6} />
          </button>
        </div>
      </header>

      {/* Mobile Sticky Horizontal Scrollable 6-Tab Bar (< 768px, NO bottom tab bar) */}
      <div className="md:hidden sticky top-0 z-20 h-[44px] bg-[var(--bg-sidebar)] border-b border-[var(--border-default)] shrink-0">
        <div className="relative h-full">
          <nav
            aria-label={t('appTitle')}
            className="h-full overflow-x-auto no-scrollbar flex items-center gap-1 px-3 pr-7"
          >
            {ADMIN_TABS.map(({ id, labelKey }) => {
              const selected = id === activeTab;
              return (
                <button
                  key={id}
                  ref={(node) => {
                    mobileTabRefs.current[id] = node;
                  }}
                  type="button"
                  aria-current={selected ? 'page' : undefined}
                  onClick={() => onSelectTab(id)}
                  className={[
                    'shrink-0 h-[30px] px-3 rounded-[7px] inline-flex items-center gap-1.5 text-[13px] font-medium whitespace-nowrap transition-colors cursor-pointer fairy-focus-ring',
                    selected
                      ? 'bg-[var(--ink-selected)] text-[var(--text-primary)]'
                      : 'text-[var(--text-secondary)] hover:bg-[var(--ink-hover)]',
                  ].join(' ')}
                >
                  <span>{t(labelKey)}</span>
                  {id === 'users' && pendingUsersCount > 0 && (
                    <span className="inline-flex items-center gap-1 text-[11px] text-[var(--warning)] tnum">
                      <span className="w-[6px] h-[6px] rounded-full bg-[var(--warning)]" />
                      <span>{pendingUsersCount}</span>
                    </span>
                  )}
                </button>
              );
            })}
          </nav>
          <div
            aria-hidden="true"
            className="pointer-events-none absolute right-0 top-0 bottom-0 w-6"
            style={{
              background: 'linear-gradient(to left, var(--bg-sidebar), transparent)',
            }}
          />
        </div>
      </div>

      {/* Main Scrollable Content Canvas */}
      <main className="flex-1 md:h-full md:overflow-y-auto px-4 py-5 md:px-8 md:py-7">
        <div className={['mx-auto w-full space-y-6', activeDef.maxWidthClass].join(' ')}>
          <div className="flex flex-wrap items-center justify-between gap-2.5 sm:gap-3">
            <h1 className="text-[20px] font-semibold tracking-[-0.02em] text-[var(--text-primary)]">
              {t(activeDef.labelKey)}
            </h1>
            {headerAction}
          </div>
          {children}
        </div>
      </main>
    </div>
  );
}
