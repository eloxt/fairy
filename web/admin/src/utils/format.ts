import type { DecisionProtocol, UsageCallGroup, UsageCallType } from '../api/types';
import { messages } from '../i18n/messages';
import type { AdminLanguage } from '../i18n/messages';

export function formatUsdFromMicros(micros: number): string {
  const safe = Number.isFinite(micros) ? micros : 0;
  const usd = safe / 1_000_000;
  if (usd === 0) return '$0.00';
  if (Math.abs(usd) < 0.01) return `$${usd.toFixed(4)}`;
  return `$${usd.toFixed(2)}`;
}

export function formatPricePerMillion(micros: number): string {
  const safe = Number.isFinite(micros) ? micros : 0;
  const usd = safe / 1_000_000;
  if (usd === 0) return '0';
  if (Number.isInteger(usd)) return String(usd);
  return parseFloat(usd.toFixed(4)).toString();
}

export function parseUsdPerMillionToMicros(raw: string): number {
  const trimmed = raw.trim();
  if (trimmed === '') return 0;
  const num = Number(trimmed);
  if (!Number.isFinite(num) || num < 0) return -1;
  return Math.round(num * 1_000_000);
}

export function formatInt(value: number): string {
  if (!Number.isFinite(value)) return '0';
  return Math.round(value).toLocaleString('en-US');
}

export function formatPercent(rate: number): string {
  if (!Number.isFinite(rate) || rate <= 0) return '0.0%';
  return `${(rate * 100).toFixed(1)}%`;
}

export function formatDateTime(iso: string | undefined | null, lang: AdminLanguage): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '—';
  const locale = lang === 'en' ? 'en-US' : 'zh-CN';
  return new Intl.DateTimeFormat(locale, {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
  }).format(d);
}

export function formatTimeHHMM(iso: string | undefined | null): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  return `${hh}:${mm}`;
}

export function formatDateInputValue(d: Date): string {
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, '0');
  const day = String(d.getDate()).padStart(2, '0');
  return `${y}-${m}-${day}`;
}

/**
 * Converts a local calendar date string (YYYY-MM-DD) to an RFC3339 timestamp with the
 * browser's local timezone offset. When exclusiveEnd is true, returns the start of the
 * next local calendar day (matching server/internal/admin/handler.go parseQueryTime).
 */
export function localDateToRFC3339(dateStr: string, exclusiveEnd = false): string | undefined {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(dateStr.trim());
  if (!match) return undefined;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const localDate = new Date(year, month - 1, day + (exclusiveEnd ? 1 : 0), 0, 0, 0, 0);
  if (Number.isNaN(localDate.getTime())) return undefined;

  const y = String(localDate.getFullYear()).padStart(4, '0');
  const m = String(localDate.getMonth() + 1).padStart(2, '0');
  const d = String(localDate.getDate()).padStart(2, '0');
  const hh = String(localDate.getHours()).padStart(2, '0');
  const mm = String(localDate.getMinutes()).padStart(2, '0');
  const ss = String(localDate.getSeconds()).padStart(2, '0');

  const offsetMin = -localDate.getTimezoneOffset();
  const sign = offsetMin >= 0 ? '+' : '-';
  const absOffset = Math.abs(offsetMin);
  const offH = String(Math.floor(absOffset / 60)).padStart(2, '0');
  const offM = String(absOffset % 60).padStart(2, '0');

  return `${y}-${m}-${d}T${hh}:${mm}:${ss}${sign}${offH}:${offM}`;
}

export function providerLabel(provider: string, lang: AdminLanguage): string {
  const dict = messages[lang];
  switch (provider) {
    case 'anthropic':
      return 'Anthropic';
    case 'openai_compat':
      return dict['provider.openaiCompat'];
    case 'gemini':
      return 'Gemini';
    case 'embedding':
      return dict['provider.embedding'];
    case 'openai_decisions':
      return dict['provider.openaiDecisions'];
    case 'systemone':
      return 'System One';
    case 'gemini_decisions':
      return dict['provider.geminiDecisions'];
    default:
      return provider.trim() || dict['common.notConfigured'];
  }
}

export function decisionProtocolDefaultBaseURL(proto: DecisionProtocol): string {
  switch (proto) {
    case 'systemone':
      return 'https://api.typesafe.ai/v1';
    case 'gemini_decisions':
      return 'https://generativelanguage.googleapis.com/v1beta';
    default:
      return 'https://api.openai.com/v1';
  }
}

export function isOfficialDecisionBaseURL(raw: string): boolean {
  const trimmed = raw.trim().replace(/\/+$/, '');
  return (
    trimmed === '' ||
    trimmed === 'https://api.openai.com/v1' ||
    trimmed === 'https://api.typesafe.ai/v1' ||
    trimmed === 'https://generativelanguage.googleapis.com/v1beta'
  );
}

export function decisionProtocolDefaultModelID(proto: DecisionProtocol): string {
  switch (proto) {
    case 'systemone':
      return 'jev-latest';
    case 'gemini_decisions':
      return 'gemini-decision-1';
    default:
      return 'gpt-6-luna';
  }
}

export function isOfficialDecisionModelID(raw: string): boolean {
  const trimmed = raw.trim();
  return (
    trimmed === '' ||
    trimmed === 'gpt-6-luna' ||
    trimmed === 'jev-latest' ||
    trimmed === 'gemini-decision-1'
  );
}

export function callGroupLabel(group: UsageCallGroup, lang: AdminLanguage): string {
  const dict = messages[lang];
  switch (group) {
    case 'chat':
      return dict['usage.group.chat'];
    case 'background_memory':
      return dict['usage.group.backgroundMemory'];
    case 'embedding':
      return dict['usage.group.embedding'];
    case 'scheduled':
      return dict['usage.group.scheduled'];
    default:
      return group;
  }
}

export function callTypeLabel(callType: UsageCallType | string, lang: AdminLanguage): string {
  const dict = messages[lang];
  switch (callType) {
    case 'chat_main':
      return dict['usage.type.chatMain'];
    case 'memory_extract':
      return dict['usage.type.memoryExtract'];
    case 'memory_sleep':
      return dict['usage.type.memorySleep'];
    case 'memory_rewrite':
      return dict['usage.type.memoryRewrite'];
    case 'topic_routing':
      return dict['usage.type.topicRouting'];
    case 'context_compact':
      return dict['usage.type.contextCompact'];
    case 'memory_embedding':
      return dict['usage.type.memoryEmbedding'];
    case 'scheduled_run':
      return dict['usage.type.scheduledRun'];
    case 'tool_search':
      return dict['usage.type.toolSearch'];
    default:
      return callType;
  }
}

export function secretPlaceholder(
  hasSaved: boolean,
  masked: string | undefined,
  emptyPlaceholder: string,
  lang: AdminLanguage,
): string {
  if (!hasSaved) {
    return emptyPlaceholder;
  }
  const dict = messages[lang];
  const cleanMasked = (masked ?? '').trim();
  if (cleanMasked) {
    return dict['secret.savedMasked'].replace('{masked}', cleanMasked);
  }
  return dict['secret.savedPlain'];
}

export async function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Fallback below
    }
  }
  try {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand('copy');
    document.body.removeChild(ta);
    return ok;
  } catch {
    return false;
  }
}
