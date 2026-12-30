import { useEffect, useState } from 'react';
import { getAdminSettings } from '../api/client';
import type { AdminSettingsSummary } from '../api/types';
import { CardRow, CardSection } from '../components/ui/Card';
import { useI18n } from '../i18n/I18nProvider';

export function SystemTab() {
  const { t } = useI18n();
  const [settings, setSettings] = useState<AdminSettingsSummary | null>(null);

  useEffect(() => {
    let active = true;
    void getAdminSettings()
      .then((res) => {
        if (active) setSettings(res);
      })
      .catch(() => {});
    return () => {
      active = false;
    };
  }, []);

  return (
    <div className="space-y-6">
      <CardSection title={t('system.promptGroup')}>
        <CardRow className="text-[13px] text-[var(--text-secondary)]">
          {t('common.readyForM3W2')}
        </CardRow>
      </CardSection>

      <CardSection title={t('system.searchGroup')}>
        <CardRow className="text-[13px] text-[var(--text-muted)]">
          {t('common.readyForM3W2')}
        </CardRow>
      </CardSection>

      <CardSection title={t('system.memoryGroup')}>
        <CardRow className="flex items-center justify-between text-[13px]">
          <span className="text-[var(--text-secondary)]">{t('system.memoryLimitLabel')}</span>
          <span className="font-medium text-[var(--text-primary)] tnum">
            {settings?.memory_budget?.hot_max_count ?? '—'}
          </span>
        </CardRow>
        <CardRow className="flex items-center justify-between text-[13px]">
          <span className="text-[var(--text-secondary)]">{t('system.scheduleLimitLabel')}</span>
          <span className="font-medium text-[var(--text-primary)] tnum">
            {settings?.schedule_policy?.max_active_per_user ?? '—'}
          </span>
        </CardRow>
      </CardSection>

      <CardSection title={t('system.storageGroup')}>
        <CardRow className="text-[13px] text-[var(--text-muted)]">
          {t('common.readyForM3W2')}
        </CardRow>
      </CardSection>
    </div>
  );
}
