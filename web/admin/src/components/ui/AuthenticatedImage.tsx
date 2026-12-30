import { useEffect, useState } from 'react';
import { fetchAuthenticatedBlob } from '../../api/client';

export interface AuthenticatedImageProps {
  src?: string | null;
  alt: string;
  fallbackText: string;
  size: number;
  roundedClass?: string;
  className?: string;
}

/**
 * Loads authenticated /v1/... image URLs using the in-memory Bearer token (via blob: URL)
 * or renders local blob:/data: preview URLs directly. Falls back to neutral monochrome
 * rounded initials (#EFEFF2 light / #2A2A2E dark) with 0.5px subtle protection border.
 */
export function AuthenticatedImage({
  src,
  alt,
  fallbackText,
  size,
  roundedClass = 'rounded-[8px]',
  className = '',
}: AuthenticatedImageProps) {
  const [resolvedUrl, setResolvedUrl] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    setFailed(false);
    if (!src) {
      setResolvedUrl(null);
      return;
    }
    if (src.startsWith('blob:') || src.startsWith('data:')) {
      setResolvedUrl(src);
      return;
    }
    const controller = new AbortController();
    let createdObjectUrl: string | null = null;
    let active = true;

    void fetchAuthenticatedBlob(src, controller.signal)
      .then((blob) => {
        if (!active) return;
        if (!blob || blob.size === 0) {
          setResolvedUrl(null);
          return;
        }
        createdObjectUrl = URL.createObjectURL(blob);
        setResolvedUrl(createdObjectUrl);
      })
      .catch(() => {
        if (active) setResolvedUrl(null);
      });

    return () => {
      active = false;
      controller.abort();
      if (createdObjectUrl) {
        URL.revokeObjectURL(createdObjectUrl);
      }
    };
  }, [src]);

  const initial = (fallbackText.trim().slice(0, 1) || '?').toUpperCase();

  if (resolvedUrl && !failed) {
    return (
      <img
        src={resolvedUrl}
        alt={alt}
        width={size}
        height={size}
        onError={() => setFailed(true)}
        style={{ width: size, height: size }}
        className={[
          'shrink-0 object-cover border-[0.5px] border-[var(--border-subtle)] bg-[var(--bg-well)]',
          roundedClass,
          className,
        ].join(' ')}
      />
    );
  }

  return (
    <div
      aria-label={alt}
      style={{ width: size, height: size }}
      className={[
        'shrink-0 flex items-center justify-center font-semibold select-none',
        'bg-[var(--bg-avatar-fallback)] text-[var(--text-primary)]',
        'border-[0.5px] border-[var(--border-subtle)]',
        size >= 44 ? 'text-[17px]' : 'text-[13px]',
        roundedClass,
        className,
      ].join(' ')}
    >
      {initial}
    </div>
  );
}
