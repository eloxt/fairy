import type { DecisionProtocol, UsageCallGroup, UsageCallType } from '../api/types';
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

export function providerLabel(provider: string, lang: AdminLanguage): string {
  const isEn = lang === 'en';
  switch (provider) {
    case 'anthropic':
      return 'Anthropic';
    case 'openai_compat':
      return isEn ? 'OpenAI Compatible' : 'OpenAI 兼容';
    case 'gemini':
      return 'Gemini';
    case 'embedding':
      return isEn ? 'Embedding' : '向量检索';
    case 'openai_decisions':
      return isEn ? 'OpenAI Decisions' : 'OpenAI 决策';
    case 'systemone':
      return 'System One';
    case 'gemini_decisions':
      return isEn ? 'Gemini Decisions' : 'Gemini 决策';
    default:
      return provider.trim() || (isEn ? 'Not configured' : '未配置');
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
  const isEn = lang === 'en';
  switch (group) {
    case 'chat':
      return isEn ? 'Main Chat' : '主对话';
    case 'background_memory':
      return isEn ? 'Background & Memory' : '后台与记忆';
    case 'embedding':
      return isEn ? 'Embedding' : '向量检索';
    case 'scheduled':
      return isEn ? 'Scheduled' : '定时任务';
    default:
      return group;
  }
}

export function callTypeLabel(callType: UsageCallType | string, lang: AdminLanguage): string {
  const isEn = lang === 'en';
  switch (callType) {
    case 'chat_main':
      return isEn ? 'Main Chat' : '主对话';
    case 'memory_extract':
      return isEn ? 'Memory Extraction' : '记忆提取';
    case 'memory_sleep':
      return isEn ? 'Nightly Consolidation' : '夜间记忆整理';
    case 'memory_rewrite':
      return isEn ? 'Memory Query Rewrite' : '记忆查询改写';
    case 'topic_routing':
      return isEn ? 'Topic Routing' : '话题路由决策';
    case 'context_compact':
      return isEn ? 'Context Compaction' : '上下文压缩';
    case 'memory_embedding':
      return isEn ? 'Memory Embedding' : '记忆向量化';
    case 'scheduled_run':
      return isEn ? 'Scheduled Reminder' : '定时提醒执行';
    case 'tool_search':
      return isEn ? 'Tool Search' : '工具检索';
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
  const cleanMasked = (masked ?? '').trim();
  if (lang === 'en') {
    return cleanMasked
      ? `Saved (${cleanMasked}), leave blank to keep`
      : 'Saved, leave blank to keep';
  }
  return cleanMasked
    ? `已保存（${cleanMasked}），留空保持不变`
    : '已保存，留空保持不变';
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
