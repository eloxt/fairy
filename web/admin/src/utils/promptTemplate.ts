import type { HighlightSpan, PlaceholderSpec, ValidationIssue, ValidationResult } from '../api/types';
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

export const DEFAULT_PLACEHOLDER_SPECS: readonly PlaceholderSpec[] = [
  {
    key: 'bot_name',
    token: '{{bot_name}}',
    label: '助手名称',
    description: '当前对话助手名称（仅 Bot 改名时变化）',
    example: 'Fairy',
    cache_scope: 'bot',
  },
  {
    key: 'local_date',
    token: '{{local_date}}',
    label: '本地日期含星期与时区',
    description: '本地日期、英文星期与 IANA 时区，不含时分秒（跨本地零点更新）',
    example: '2026-12-29 (Tuesday, Asia/Shanghai)',
    cache_scope: 'daily_midnight',
  },
  {
    key: 'date',
    token: '{{date}}',
    label: '纯本地日期',
    description: '纯本地日期 YYYY-MM-DD（跨本地零点更新）',
    example: '2026-12-29',
    cache_scope: 'daily_midnight',
  },
  {
    key: 'weekday',
    token: '{{weekday}}',
    label: '本地英文星期',
    description: '本地英文星期名（跨本地零点更新）',
    example: 'Tuesday',
    cache_scope: 'daily_midnight',
  },
  {
    key: 'timezone',
    token: '{{timezone}}',
    label: '用户时区',
    description: '用户当前生效的 IANA 时区名',
    example: 'Asia/Shanghai',
    cache_scope: 'daily_midnight',
  },
  {
    key: 'procedural_preferences',
    token: '{{procedural_preferences}}',
    label: '长期交互与工作流偏好',
    description: '当前 Epoch 锚定的用户长期交互与工作流偏好（为空时自动折叠空标题与多余空行）',
    example: '- 回答优先结论先行\n- 代码变更附带简要验证说明',
    cache_scope: 'epoch_pinned',
  },
];

export function normalizeTemplate(raw: string): string {
  if (!raw.includes('\r')) return raw;
  return raw.replace(/\r\n/g, '\n').replace(/\r/g, '\n');
}

export function countTemplateRunes(raw: string): number {
  return Array.from(normalizeTemplate(raw)).length;
}

/**
 * 1:1 TypeScript mirror of shared/prompttmpl/prompttmpl.go ValidateTemplate.
 * Reports the 5 save-blocking error classes and 4 non-blocking protocol warnings,
 * plus exact rune-indexed highlight spans for valid placeholders and syntax errors.
 */
export function validatePromptTemplate(raw: string, lang: AdminLanguage = 'zh-CN'): ValidationResult {
  const normalized = normalizeTemplate(raw);
  const chars = Array.from(normalized);
  const runeCount = chars.length;

  const blockers: ValidationIssue[] = [];
  const warnings: ValidationIssue[] = [];
  const usedPlaceholders: string[] = [];
  const highlights: HighlightSpan[] = [];

  const isEn = lang === 'en';

  if (normalized.trim() === '') {
    blockers.push({
      code: 'EMPTY_TEMPLATE',
      message: isEn ? 'System prompt cannot be empty.' : '系统提示词不能为空。',
    });
  }

  if (runeCount > MAX_TEMPLATE_RUNES) {
    blockers.push({
      code: 'TOO_LONG',
      message: isEn
        ? `Current length ${runeCount.toLocaleString()} chars exceeds the ${MAX_TEMPLATE_RUNES.toLocaleString()} limit.`
        : `当前长度 ${runeCount.toLocaleString()} 字符，已超过 ${MAX_TEMPLATE_RUNES.toLocaleString()} 字符上限，请精简后再保存。`,
    });
  }

  const usedSet = new Set<string>();
  const seenUnknown = new Set<string>();
  let hasFullwidthBlocker = false;
  let hasUnclosedBlocker = false;

  const addFullwidth = (sr: number, er: number) => {
    highlights.push({
      start_byte: sr,
      end_byte: er,
      start_rune: sr,
      end_rune: er,
      kind: 'syntax_error',
      code: 'FULLWIDTH_BRACE',
    });
    if (!hasFullwidthBlocker) {
      hasFullwidthBlocker = true;
      blockers.push({
        code: 'FULLWIDTH_BRACE',
        message: isEn
          ? 'Full-width braces (｛｛...｝｝) detected. Use ASCII double braces {{...}} instead.'
          : '检测到中文全角花括号（如 ｛｛...｝｝），请改为英文半角双花括号 {{...}}。',
      });
    }
  };

  const addUnclosed = (sr: number, er: number) => {
    highlights.push({
      start_byte: sr,
      end_byte: er,
      start_rune: sr,
      end_rune: er,
      kind: 'syntax_error',
      code: 'UNCLOSED_BRACE',
    });
    if (!hasUnclosedBlocker) {
      hasUnclosedBlocker = true;
      blockers.push({
        code: 'UNCLOSED_BRACE',
        message: isEn
          ? 'Unclosed, stray, or nested {{ / }} braces found. Check highlighted spans.'
          : '存在未闭合、孤立或嵌套的 {{ / }} 花括号，请检查编辑器中标红位置。',
      });
    }
  };

  const addUnknown = (sr: number, er: number, inner: string) => {
    const token = `{{${inner}}}`;
    highlights.push({
      start_byte: sr,
      end_byte: er,
      start_rune: sr,
      end_rune: er,
      kind: 'syntax_error',
      code: 'UNKNOWN_PLACEHOLDER',
    });
    if (seenUnknown.has(token)) return;
    seenUnknown.add(token);

    const trimmed = inner.trim();
    let msg: string;
    if (ALLOWED_SET.has(trimmed) && trimmed !== inner) {
      msg = isEn
        ? `Placeholder ${token} cannot contain spaces inside braces. Use {{${trimmed}}}.`
        : `占位符 ${token} 花括号内不能包含多余空白，请改为 {{${trimmed}}}。`;
    } else if (DYNAMIC_REJECTED_HINTS.has(trimmed.toLowerCase())) {
      msg = isEn
        ? `Dynamic placeholder ${token} is disallowed to protect KV cache hit rate. Allowed: {{bot_name}}, {{local_date}}, {{date}}, {{weekday}}, {{timezone}}, {{procedural_preferences}}.`
        : `不支持动态占位符 ${token}（为保护 KV Cache 命中率，系统提示词禁止插入动态变量）。仅允许使用：{{bot_name}}、{{local_date}}、{{date}}、{{weekday}}、{{timezone}}、{{procedural_preferences}}。`;
    } else {
      msg = isEn
        ? `Unsupported placeholder: ${token}. Allowed: {{bot_name}}, {{local_date}}, {{date}}, {{weekday}}, {{timezone}}, {{procedural_preferences}}.`
        : `包含未支持的占位符：${token}。仅允许使用：{{bot_name}}、{{local_date}}、{{date}}、{{weekday}}、{{timezone}}、{{procedural_preferences}}。`;
    }
    blockers.push({
      code: 'UNKNOWN_PLACEHOLDER',
      message: msg,
      placeholder: token,
    });
  };

  const isOpenBrace = (c: string) => c === '{' || c === '｛';
  const isCloseBrace = (c: string) => c === '}' || c === '｝';
  const isOpenPair = (i: number): { ok: boolean; fw: boolean } => {
    if (i + 1 >= chars.length) return { ok: false, fw: false };
    const r1 = chars[i]!;
    const r2 = chars[i + 1]!;
    if (isOpenBrace(r1) && isOpenBrace(r2)) {
      return { ok: true, fw: r1 === '｛' || r2 === '｛' };
    }
    return { ok: false, fw: false };
  };
  const isClosePair = (i: number): { ok: boolean; fw: boolean } => {
    if (i + 1 >= chars.length) return { ok: false, fw: false };
    const r1 = chars[i]!;
    const r2 = chars[i + 1]!;
    if (isCloseBrace(r1) && isCloseBrace(r2)) {
      return { ok: true, fw: r1 === '｝' || r2 === '｝' };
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
      if (inner.includes('｛') || inner.includes('｝')) {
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
        highlights.push({
          start_byte: i,
          end_byte: endR,
          start_rune: i,
          end_rune: endR,
          kind: 'valid_placeholder',
        });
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
      message: isEn
        ? 'Missing `send_message`: replies may fail standard delivery and trigger fallback retries.'
        : '缺少 send_message：模型可能无法通过标准通道发送可见回复，易触发补救重试。',
    });
  }
  if (!normalized.includes('<fairy_status>')) {
    warnings.push({
      code: 'MISSING_FAIRY_STATUS',
      message: isEn
        ? 'Missing `<fairy_status>`: live progress indicators may not appear while waiting.'
        : '缺少 <fairy_status>：等待期间可能无法展示自然进度提示。',
    });
  }
  if (!normalized.includes('<retrieved_context>')) {
    warnings.push({
      code: 'MISSING_RETRIEVED_CONTEXT',
      message: isEn
        ? 'Missing `<retrieved_context>`: prompt-injection boundary for retrieved data may be weakened.'
        : '缺少 <retrieved_context>：外部检索内容的防注入隔离边界可能减弱。',
    });
  }
  if (!usedSet.has('procedural_preferences')) {
    warnings.push({
      code: 'MISSING_PROCEDURAL_PLACEHOLDER',
      message: isEn
        ? 'Missing `{{procedural_preferences}}`: long-term user workflow preferences will not be injected.'
        : '缺少 {{procedural_preferences}}：用户的长期交互与工作流偏好将不会被注入。',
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
