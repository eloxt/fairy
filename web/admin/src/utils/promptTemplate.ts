import type { HighlightSpan, PlaceholderSpec, ValidationIssue, ValidationResult } from '../api/types';
import { messages } from '../i18n/messages';
import type { AdminLanguage } from '../i18n/messages';

export const MAX_TEMPLATE_RUNES = 32000;

export const ALLOWED_PLACEHOLDER_KEYS = [
  'bot_name',
  'local_date',
  'date',
  'weekday',
  'timezone',
  'procedural_preferences',
] as const;

export type AllowedPlaceholderKey = (typeof ALLOWED_PLACEHOLDER_KEYS)[number];

const ALLOWED_SET = new Set<string>(ALLOWED_PLACEHOLDER_KEYS);

const DYNAMIC_REJECTED_HINTS = new Set<string>([
  'time',
  'now',
  'current_time',
  'local_time',
  'timestamp',
  'datetime',
  'user_memory',
  'hot_memories',
  'memories',
  'recent_messages',
  'retrieved_context',
]);

const PLACEHOLDER_BASE_META: readonly {
  key: AllowedPlaceholderKey;
  token: string;
  example: string;
  cache_scope: string;
}[] = [
  {
    key: 'bot_name',
    token: '{{bot_name}}',
    example: 'Fairy',
    cache_scope: 'bot',
  },
  {
    key: 'local_date',
    token: '{{local_date}}',
    example: '2026-12-29 (Tuesday, Asia/Shanghai)',
    cache_scope: 'daily_midnight',
  },
  {
    key: 'date',
    token: '{{date}}',
    example: '2026-12-29',
    cache_scope: 'daily_midnight',
  },
  {
    key: 'weekday',
    token: '{{weekday}}',
    example: 'Tuesday',
    cache_scope: 'daily_midnight',
  },
  {
    key: 'timezone',
    token: '{{timezone}}',
    example: 'Asia/Shanghai',
    cache_scope: 'daily_midnight',
  },
  {
    key: 'procedural_preferences',
    token: '{{procedural_preferences}}',
    example: '- Concise answers first\n- Include verification steps',
    cache_scope: 'epoch_pinned',
  },
];

export function localizedPlaceholderLabel(
  key: string,
  lang: AdminLanguage,
  fallback?: string,
): string {
  const dict = messages[lang];
  switch (key) {
    case 'bot_name':
      return dict['prompt.ph.bot_name.label'];
    case 'local_date':
      return dict['prompt.ph.local_date.label'];
    case 'date':
      return dict['prompt.ph.date.label'];
    case 'weekday':
      return dict['prompt.ph.weekday.label'];
    case 'timezone':
      return dict['prompt.ph.timezone.label'];
    case 'procedural_preferences':
      return dict['prompt.ph.procedural_preferences.label'];
    default:
      return fallback || key;
  }
}

export function localizedPlaceholderDescription(
  key: string,
  lang: AdminLanguage,
  fallback?: string,
): string {
  const dict = messages[lang];
  switch (key) {
    case 'bot_name':
      return dict['prompt.ph.bot_name.desc'];
    case 'local_date':
      return dict['prompt.ph.local_date.desc'];
    case 'date':
      return dict['prompt.ph.date.desc'];
    case 'weekday':
      return dict['prompt.ph.weekday.desc'];
    case 'timezone':
      return dict['prompt.ph.timezone.desc'];
    case 'procedural_preferences':
      return dict['prompt.ph.procedural_preferences.desc'];
    default:
      return fallback || '';
  }
}

export function getDefaultPlaceholderSpecs(lang: AdminLanguage = 'zh-CN'): PlaceholderSpec[] {
  return PLACEHOLDER_BASE_META.map((item) => ({
    key: item.key,
    token: item.token,
    label: localizedPlaceholderLabel(item.key, lang),
    description: localizedPlaceholderDescription(item.key, lang),
    example: item.example,
    cache_scope: item.cache_scope,
  }));
}

export const DEFAULT_PLACEHOLDER_SPECS: readonly PlaceholderSpec[] =
  getDefaultPlaceholderSpecs('zh-CN');

export function normalizeTemplate(raw: string): string {
  if (!raw.includes('\r')) return raw;
  return raw.replace(/\r\n/g, '\n').replace(/\r/g, '\n');
}

export function countTemplateRunes(raw: string): number {
  return Array.from(normalizeTemplate(raw)).length;
}

function utf8ByteLengthOfChar(ch: string): number {
  const cp = ch.codePointAt(0) ?? 0;
  if (cp <= 0x7f) return 1;
  if (cp <= 0x7ff) return 2;
  if (cp <= 0xffff) return 3;
  return 4;
}

/**
 * 1:1 TypeScript mirror of shared/prompttmpl/prompttmpl.go ValidateTemplate.
 * Reports the 5 save-blocking error classes and 4 non-blocking protocol warnings,
 * plus exact rune-indexed AND true UTF-8 byte-indexed highlight spans for valid placeholders
 * and syntax errors (accurate after multi-byte CJK / emoji runes).
 */
export function validatePromptTemplate(raw: string, lang: AdminLanguage = 'zh-CN'): ValidationResult {
  const dict = messages[lang];
  const normalized = normalizeTemplate(raw);
  const chars = Array.from(normalized);
  const runeCount = chars.length;

  // Precompute true UTF-8 byte offsets per rune boundary (length = runeCount + 1).
  const runeToByte = new Array<number>(runeCount + 1);
  let byteCursor = 0;
  for (let i = 0; i < runeCount; i += 1) {
    runeToByte[i] = byteCursor;
    byteCursor += utf8ByteLengthOfChar(chars[i]!);
  }
  runeToByte[runeCount] = byteCursor;

  const blockers: ValidationIssue[] = [];
  const warnings: ValidationIssue[] = [];
  const usedPlaceholders: string[] = [];
  const highlights: HighlightSpan[] = [];

  if (normalized.trim() === '') {
    blockers.push({
      code: 'EMPTY_TEMPLATE',
      message: dict['prompt.err.empty'],
    });
  }

  if (runeCount > MAX_TEMPLATE_RUNES) {
    blockers.push({
      code: 'TOO_LONG',
      message: dict['prompt.err.tooLong']
        .replace('{count}', runeCount.toLocaleString('en-US'))
        .replace('{max}', MAX_TEMPLATE_RUNES.toLocaleString('en-US')),
    });
  }

  const usedSet = new Set<string>();
  const seenUnknown = new Set<string>();
  let hasFullwidthBlocker = false;
  let hasUnclosedBlocker = false;

  const pushSpan = (sr: number, er: number, kind: HighlightSpan['kind'], code?: string) => {
    highlights.push({
      start_byte: runeToByte[sr] ?? 0,
      end_byte: runeToByte[er] ?? byteCursor,
      start_rune: sr,
      end_rune: er,
      kind,
      ...(code ? { code } : {}),
    });
  };

  const addFullwidth = (sr: number, er: number) => {
    pushSpan(sr, er, 'syntax_error', 'FULLWIDTH_BRACE');
    if (!hasFullwidthBlocker) {
      hasFullwidthBlocker = true;
      blockers.push({
        code: 'FULLWIDTH_BRACE',
        message: dict['prompt.err.fullwidthBrace'],
      });
    }
  };

  const addUnclosed = (sr: number, er: number) => {
    pushSpan(sr, er, 'syntax_error', 'UNCLOSED_BRACE');
    if (!hasUnclosedBlocker) {
      hasUnclosedBlocker = true;
      blockers.push({
        code: 'UNCLOSED_BRACE',
        message: dict['prompt.err.unclosedBrace'],
      });
    }
  };

  const addUnknown = (sr: number, er: number, inner: string) => {
    const token = `{{${inner}}}`;
    pushSpan(sr, er, 'syntax_error', 'UNKNOWN_PLACEHOLDER');
    if (seenUnknown.has(token)) return;
    seenUnknown.add(token);

    const trimmed = inner.trim();
    let msg: string;
    if (ALLOWED_SET.has(trimmed) && trimmed !== inner) {
      msg = dict['prompt.err.spaceInPlaceholder']
        .replace('{token}', token)
        .replace('{suggested}', `{{${trimmed}}}`);
    } else if (DYNAMIC_REJECTED_HINTS.has(trimmed.toLowerCase())) {
      msg = dict['prompt.err.dynamicPlaceholder'].replace('{token}', token);
    } else {
      msg = dict['prompt.err.unknownPlaceholder'].replace('{token}', token);
    }
    blockers.push({
      code: 'UNKNOWN_PLACEHOLDER',
      message: msg,
      placeholder: token,
    });
  };

  const isOpenBrace = (c: string) => c === '{' || c === '\uff5b';
  const isCloseBrace = (c: string) => c === '}' || c === '\uff5d';
  const isOpenPair = (i: number): { ok: boolean; fw: boolean } => {
    if (i + 1 >= chars.length) return { ok: false, fw: false };
    const r1 = chars[i]!;
    const r2 = chars[i + 1]!;
    if (isOpenBrace(r1) && isOpenBrace(r2)) {
      return { ok: true, fw: r1 === '\uff5b' || r2 === '\uff5b' };
    }
    return { ok: false, fw: false };
  };
  const isClosePair = (i: number): { ok: boolean; fw: boolean } => {
    if (i + 1 >= chars.length) return { ok: false, fw: false };
    const r1 = chars[i]!;
    const r2 = chars[i + 1]!;
    if (isCloseBrace(r1) && isCloseBrace(r2)) {
      return { ok: true, fw: r1 === '\uff5d' || r2 === '\uff5d' };
    }
    return { ok: false, fw: false };
  };

  const n = chars.length;
  for (let i = 0; i < n; ) {
    const open = isOpenPair(i);
    if (open.ok) {
      if (!open.fw && i + 2 < n && chars[i + 2] === '{') {
        let j = i + 3;
        while (j < n && chars[j] === '{') j += 1;
        let k = j;
        let matchedEnd = -1;
        while (k < n && chars[k] !== '\n') {
          if (chars[k] === '}' && k + 1 < n && chars[k + 1] === '}') {
            let m = k + 2;
            while (m < n && chars[m] === '}') m += 1;
            matchedEnd = m;
            break;
          }
          if (chars[k] === '{' && k + 1 < n && chars[k + 1] === '{') {
            break;
          }
          k += 1;
        }
        const endR = matchedEnd > 0 ? matchedEnd : j;
        addUnclosed(i, endR);
        i = endR;
        continue;
      }

      let j = i + 2;
      let foundClose = false;
      let closeFW = false;
      while (j < n) {
        if (chars[j] === '\n') break;
        if (isOpenPair(j).ok) break;
        const c = isClosePair(j);
        if (c.ok) {
          foundClose = true;
          closeFW = c.fw;
          break;
        }
        j += 1;
      }

      if (!foundClose) {
        const endR = i + 2;
        if (open.fw) addFullwidth(i, endR);
        else addUnclosed(i, endR);
        i = endR;
        continue;
      }

      const endR = j + 2;
      if (open.fw || closeFW) {
        addFullwidth(i, endR);
        i = endR;
        continue;
      }

      const inner = chars.slice(i + 2, j).join('');
      if (inner.includes('\uff5b') || inner.includes('\uff5d')) {
        addFullwidth(i, endR);
        i = endR;
        continue;
      }
      if (inner.includes('{') || inner.includes('}')) {
        addUnclosed(i, endR);
        i = endR;
        continue;
      }

      if (ALLOWED_SET.has(inner)) {
        pushSpan(i, endR, 'valid_placeholder');
        if (!usedSet.has(inner)) {
          usedSet.add(inner);
          usedPlaceholders.push(inner);
        }
      } else {
        addUnknown(i, endR, inner);
      }
      i = endR;
      continue;
    }

    const close = isClosePair(i);
    if (close.ok) {
      let endR = i + 2;
      if (close.fw) {
        addFullwidth(i, endR);
      } else {
        while (endR < n && chars[endR] === '}') endR += 1;
        addUnclosed(i, endR);
      }
      i = endR;
      continue;
    }

    i += 1;
  }

  // 4 non-blocking protocol warnings (matching shared/prompttmpl/prompttmpl.go).
  if (!normalized.includes('send_message')) {
    warnings.push({
      code: 'MISSING_SEND_MESSAGE',
      message: dict['prompt.warn.missingSendMessage'],
    });
  }
  if (!normalized.includes('<fairy_status>')) {
    warnings.push({
      code: 'MISSING_FAIRY_STATUS',
      message: dict['prompt.warn.missingFairyStatus'],
    });
  }
  if (!normalized.includes('<retrieved_context>')) {
    warnings.push({
      code: 'MISSING_RETRIEVED_CONTEXT',
      message: dict['prompt.warn.missingRetrievedContext'],
    });
  }
  if (!usedSet.has('procedural_preferences')) {
    warnings.push({
      code: 'MISSING_PROCEDURAL_PLACEHOLDER',
      message: dict['prompt.warn.missingProcedural'],
    });
  }

  return {
    valid: blockers.length === 0,
    blockers,
    warnings,
    used_placeholders: usedPlaceholders,
    highlights,
    rune_count: runeCount,
    sha256_prefix: '',
  };
}
