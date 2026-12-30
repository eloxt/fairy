import { useEffect, useState } from 'react';
import { listAdminUsers } from '../api/client';
import type { UserDTO } from '../api/types';
import { CardRow, CardSection } from '../components/ui/Card';
import { useI18n } from '../i18n/I18nProvider';

export function UsersTab({ onPendingCountChange }: { onPendingCountChange?: (n: number) => void }) {
  const { t } = useI18n();
  const [users, setUsers] = useState<UserDTO[]>([]);
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    let active = true;
    void listAdminUsers()
      .then((list) => {
        if (!active) return;
        setUsers(list);
        onPendingCountChange?.(list.filter((u) => u.status === 'pending').length);
      })
      .catch(() => {})
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [onPendingCountChange]);

  const pendingCount = users.filter((u) => u.status === 'pending').length;

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center gap-2 text-[12.5px]">
        <span className="px-2.5 py-1 rounded-full bg-[var(--ink-selected)] text-[var(--text-primary)] font-medium tnum">
          {t('users.all')} ({users.length})
        </span>
        <span className="px-2.5 py-1 rounded-full bg-[var(--bg-surface)] border border-[var(--border-default)] text-[var(--text-secondary)] inline-flex items-center gap-1.5 tnum">
          {pendingCount > 0 && <span className="w-[6px] h-[6px] rounded-full bg-[var(--warning)]" />}
          <span>
            {t('users.pending')} ({pendingCount})
          </span>
        </span>
      </div>

      <CardSection>
        {loading ? (
          <CardRow className="text-[13px] text-[var(--text-muted)]">{t('common.loading')}</CardRow>
        ) : users.length === 0 ? (
          <CardRow className="text-[13px] text-[var(--text-muted)]">{t('users.empty')}</CardRow>
        ) : (
          users.map((u) => (
            <CardRow key={u.id} className="flex items-center justify-between gap-3">
              <div className="min-w-0">
                <div className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                  {u.nickname || u.email}
                </div>
                <div className="text-[12px] text-[var(--text-muted)] truncate">{u.email}</div>
              </div>
              <div className="flex items-center gap-2 shrink-0 text-[12px]">
                <span className="text-[var(--text-secondary)]">{u.role}</span>
                {u.status === 'pending' && (
                  <span className="px-2 py-0.5 rounded-full bg-[var(--warning)]/15 text-[var(--warning)] font-medium">
                    {t('users.pending')}
                  </span>
                )}
                {u.status === 'disabled' && (
                  <span className="px-2 py-0.5 rounded-full bg-[var(--bg-well)] text-[var(--text-muted)] font-medium">
                    {t('users.disabled')}
                  </span>
                )}
                {u.status === 'rejected' && (
                  <span className="px-2 py-0.5 rounded-full bg-[var(--danger)]/15 text-[var(--danger)] font-medium">
                    {t('users.rejected')}
                  </span>
                )}
              </div>
            </CardRow>
          ))
        )}
      </CardSection>
    </div>
  );
}
