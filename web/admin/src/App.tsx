import { useCallback, useEffect, useRef, useState } from 'react';
import { listAdminUsers } from './api/client';
import { AuthProvider, useAuth } from './auth/AuthProvider';
import { LoginPage } from './auth/LoginPage';
import { SsoCallbackPage } from './auth/SsoCallbackPage';
import { ObsidianLogo } from './components/ui/ObsidianLogo';
import { ToastProvider } from './components/ui/Toast';
import { I18nProvider, useI18n } from './i18n/I18nProvider';
import { AdminShell } from './layout/AdminShell';
import { useAdminRouter } from './router/useAdminRouter';
import type { AdminTabId } from './router/useAdminRouter';
import { ConnectionsTab } from './tabs/ConnectionsTab';
import { ModelsTab } from './tabs/ModelsTab';
import { SkillsHeaderActions, SkillsTab } from './tabs/SkillsTab';
import type { SkillsTabHandle } from './tabs/SkillsTab';
import { SystemTab } from './tabs/SystemTab';
import { UsageTab } from './tabs/UsageTab';
import { UsersTab } from './tabs/UsersTab';
import { ThemeProvider } from './theme/ThemeProvider';

function AdminAppContent() {
  const { route, navigate } = useAdminRouter();
  const { status, user, signOut } = useAuth();
  const { t } = useI18n();
  const [pendingUsersCount, setPendingUsersCount] = useState(0);
  const skillsTabRef = useRef<SkillsTabHandle | null>(null);

  // Load pending users count once authenticated so the Users nav badge displays promptly.
  useEffect(() => {
    if (status !== 'authenticated') {
      setPendingUsersCount(0);
      return;
    }
    let active = true;
    void listAdminUsers('pending')
      .then((pending) => {
        if (active) setPendingUsersCount(pending.length);
      })
      .catch(() => {});
    return () => {
      active = false;
    };
  }, [status]);

  // Redirect unauthenticated users on protected routes to /admin/login, and authenticated users off /admin/login.
  useEffect(() => {
    if (route.kind === 'sso') return;
    if (status === 'unauthenticated' && route.kind !== 'login') {
      navigate({ kind: 'login' }, { replace: true });
    } else if (status === 'authenticated' && route.kind === 'login') {
      navigate({ kind: 'tab', tab: 'models' }, { replace: true });
    }
  }, [route.kind, status, navigate]);

  const handleSsoSuccess = useCallback(() => {
    navigate({ kind: 'tab', tab: 'models' }, { replace: true });
  }, [navigate]);

  const handleSsoExpired = useCallback(() => {
    navigate({ kind: 'login' }, { replace: true });
  }, [navigate]);

  const handleLoginSuccess = useCallback(() => {
    navigate({ kind: 'tab', tab: 'models' }, { replace: true });
  }, [navigate]);

  const handleSelectTab = useCallback(
    (tab: AdminTabId) => {
      navigate({ kind: 'tab', tab });
    },
    [navigate],
  );

  const handleSignOut = useCallback(async () => {
    await signOut();
    navigate({ kind: 'login' }, { replace: true });
  }, [signOut, navigate]);

  if (route.kind === 'sso') {
    return <SsoCallbackPage onSuccess={handleSsoSuccess} onExpired={handleSsoExpired} />;
  }

  if (status === 'checking') {
    return (
      <main className="min-h-full flex flex-col items-center justify-center bg-[var(--bg-canvas)] px-5">
        <div className="flex flex-col items-center gap-4">
          <ObsidianLogo size={40} />
          <div className="flex items-center gap-2.5 text-[13.5px] text-[var(--text-secondary)]">
            <span
              aria-hidden="true"
              className="inline-block w-4 h-4 rounded-full border-[1.5px] border-[var(--border-default)] border-t-[var(--text-primary)] fairy-spinner"
            />
            <span>{t('auth.checkingSession')}</span>
          </div>
        </div>
      </main>
    );
  }

  if (status !== 'authenticated' || !user) {
    return <LoginPage onSuccess={handleLoginSuccess} />;
  }

  const activeTab: AdminTabId = route.kind === 'tab' ? route.tab : 'models';

  const headerAction =
    activeTab === 'skills' ? (
      <SkillsHeaderActions
        onImport={() => skillsTabRef.current?.openImport()}
        onCreate={() => skillsTabRef.current?.openCreate()}
      />
    ) : undefined;

  return (
    <AdminShell
      activeTab={activeTab}
      onSelectTab={handleSelectTab}
      user={user}
      pendingUsersCount={pendingUsersCount}
      onSignOut={() => void handleSignOut()}
      headerAction={headerAction}
    >
      {activeTab === 'models' && <ModelsTab />}
      {activeTab === 'connections' && <ConnectionsTab />}
      {activeTab === 'skills' && <SkillsTab ref={skillsTabRef} />}
      {activeTab === 'users' && <UsersTab onPendingCountChange={setPendingUsersCount} />}
      {activeTab === 'system' && <SystemTab />}
      {activeTab === 'usage' && <UsageTab />}
    </AdminShell>
  );
}

export function App() {
  return (
    <ThemeProvider>
      <I18nProvider>
        <ToastProvider>
          <AuthProvider>
            <AdminAppContent />
          </AuthProvider>
        </ToastProvider>
      </I18nProvider>
    </ThemeProvider>
  );
}
