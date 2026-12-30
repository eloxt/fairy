import { CardRow, CardSection } from '../components/ui/Card';
import { useI18n } from '../i18n/I18nProvider';

export function ConnectionsTab() {
  const { t } = useI18n();
  return (
    <div className="space-y-6">
      <CardSection title={t('connections.oauthGroup')}>
        <CardRow className="text-[13px] text-[var(--text-secondary)]">
          {t('connections.placeholderHint')}
        </CardRow>
      </CardSection>

      <CardSection title={t('connections.sharedMcpGroup')}>
        <CardRow className="text-[13px] text-[var(--text-muted)]">
          {t('common.readyForM3W2')}
        </CardRow>
      </CardSection>

      <CardSection title={t('connections.personalPolicyGroup')}>
        <CardRow className="text-[13px] text-[var(--text-muted)]">
          {t('common.readyForM3W2')}
        </CardRow>
      </CardSection>
    </div>
  );
}
