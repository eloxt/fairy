import { useEffect, useState } from 'react';
import { listAdminModels } from '../api/client';
import type { AdminModelSummary } from '../api/types';
import { CardRow, CardSection } from '../components/ui/Card';
import { useI18n } from '../i18n/I18nProvider';

export function ModelsTab() {
  const { t } = useI18n();
  const [models, setModels] = useState<AdminModelSummary[]>([]);
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    let active = true;
    void listAdminModels()
      .then((list) => {
        if (active) setModels(list);
      })
      .catch(() => {
        // Skeleton stays resilient when backend data is empty/unavailable in unit runs.
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, []);

  return (
    <div className="space-y-6">
      <CardSection title={t('models.chatGroup')}>
        {loading ? (
          <CardRow className="text-[13px] text-[var(--text-muted)]">{t('common.loading')}</CardRow>
        ) : models.length === 0 ? (
          <CardRow className="text-[13px] text-[var(--text-muted)]">{t('models.empty')}</CardRow>
        ) : (
          models.map((m) => (
            <CardRow key={m.id} className="flex items-center justify-between gap-3">
              <div className="min-w-0">
                <div className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                  {m.display_name || m.provider_model_id}
                </div>
                <div className="text-[12px] text-[var(--text-muted)] truncate font-mono-code">
                  {m.provider} · {m.provider_model_id}
                </div>
              </div>
              {m.is_default && (
                <span className="shrink-0 text-[11.5px] font-medium px-2 py-0.5 rounded-full bg-[var(--accent-bg)] text-[var(--accent-fg)]">
                  {t('common.active')}
                </span>
              )}
            </CardRow>
          ))
        )}
      </CardSection>

      <CardSection title={t('models.auxGroup')}>
        <CardRow className="text-[13px] text-[var(--text-secondary)]">
          {t('common.readyForM3W2')}
        </CardRow>
      </CardSection>

      <CardSection title={t('models.decisionGroup')}>
        <CardRow className="flex items-center justify-between text-[13px] text-[var(--text-secondary)]">
          <span>{t('models.decisionGroup')}</span>
          <span className="text-[var(--text-muted)]">{t('common.notConfigured')}</span>
        </CardRow>
      </CardSection>

      <CardSection title={t('models.embeddingGroup')}>
        <CardRow className="flex items-center justify-between text-[13px] text-[var(--text-secondary)]">
          <span>{t('models.embeddingGroup')}</span>
          <span className="text-[var(--text-muted)]">{t('common.notConfigured')}</span>
        </CardRow>
      </CardSection>
    </div>
  );
}
