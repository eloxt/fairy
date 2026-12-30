import { Card, CardRow, CardSection } from '../components/ui/Card';
import { useI18n } from '../i18n/I18nProvider';

export function UsageTab() {
  const { t } = useI18n();
  const kpis = [
    { label: t('usage.totalCost'), value: '$0.00' },
    { label: t('usage.inputTokens'), value: '0' },
    { label: t('usage.outputTokens'), value: '0' },
    { label: t('usage.cacheHitRate'), value: '0.0%' },
  ];

  return (
    <div className="space-y-6">
      <div className="grid grid-cols-2 md:grid-cols-4 gap-3">
        {kpis.map((item) => (
          <Card key={item.label} className="p-3.5">
            <div className="text-[12px] text-[var(--text-muted)]">{item.label}</div>
            <div className="mt-1.5 text-[22px] font-semibold tracking-[-0.02em] text-[var(--text-primary)] tnum">
              {item.value}
            </div>
          </Card>
        ))}
      </div>

      <CardSection>
        <CardRow className="text-[13px] text-[var(--text-secondary)]">
          {t('usage.placeholderHint')}
        </CardRow>
      </CardSection>
    </div>
  );
}
