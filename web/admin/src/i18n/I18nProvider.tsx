import { createContext, useCallback, useContext, useEffect, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import { setApiLanguage } from '../api/client';
import { messages } from './messages';
import type { AdminLanguage, MessageKey } from './messages';

export const LANG_STORAGE_KEY = 'fairy_admin_lang';

export function detectInitialLanguage(): AdminLanguage {
  try {
    const saved = window.localStorage.getItem(LANG_STORAGE_KEY);
    if (saved === 'zh-CN' || saved === 'en') {
      return saved;
    }
  } catch {
    // Ignore storage access errors in private contexts.
  }
  const navLang = (typeof navigator !== 'undefined' ? navigator.language : '') || '';
  return navLang.toLowerCase().startsWith('zh') ? 'zh-CN' : 'en';
}

interface I18nContextValue {
  language: AdminLanguage;
  setLanguage: (lang: AdminLanguage) => void;
  toggleLanguage: () => void;
  t: (key: MessageKey) => string;
}

const I18nContext = createContext<I18nContextValue | null>(null);

export function I18nProvider({ children }: { children: ReactNode }) {
  const [language, setLanguageState] = useState<AdminLanguage>(() => {
    const initial = detectInitialLanguage();
    setApiLanguage(initial);
    return initial;
  });

  useEffect(() => {
    setApiLanguage(language);
    document.documentElement.lang = language;
    document.title = messages[language].appTitle;
    try {
      window.localStorage.setItem(LANG_STORAGE_KEY, language);
    } catch {
      // Ignore storage quota errors.
    }
  }, [language]);

  const setLanguage = useCallback((next: AdminLanguage) => {
    setLanguageState(next);
  }, []);

  const toggleLanguage = useCallback(() => {
    setLanguageState((prev) => (prev === 'zh-CN' ? 'en' : 'zh-CN'));
  }, []);

  const t = useCallback(
    (key: MessageKey): string => messages[language][key] ?? key,
    [language],
  );

  const value = useMemo(
    () => ({ language, setLanguage, toggleLanguage, t }),
    [language, setLanguage, toggleLanguage, t],
  );

  return <I18nContext.Provider value={value}>{children}</I18nContext.Provider>;
}

export function useI18n(): I18nContextValue {
  const ctx = useContext(I18nContext);
  if (!ctx) {
    throw new Error('useI18n must be used within I18nProvider');
  }
  return ctx;
}

export function useOptionalI18n(): I18nContextValue | null {
  return useContext(I18nContext);
}
