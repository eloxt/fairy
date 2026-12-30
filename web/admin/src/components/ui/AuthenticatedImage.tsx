import { useEffect, useRef, useState } from 'react';
import { fetchAuthenticatedBlob, isAllowedRasterImageMime } from '../../api/client';

const SAFE_RASTER_DATA_URL_RE = /^data:image\/(png|jpeg|webp);base64,/i;

export interface AuthenticatedImageProps {
  src?: string | null;
  alt: string;
  fallbackText: string;
  size: number;
  roundedClass?: string;
  className?: string;
}

/**
 * Loads authenticated /v1/... raster image URLs using the in-memory Bearer token (via blob: URL)
 * or renders safe local blob:/data: preview URLs directly. Strictly rejects SVG (image/svg+xml and
 * data:image/svg+xml) and avoids stale onError lockouts when switching src version query params.
 * Falls back to neutral monochrome rounded initials (#EFEFF2 light / #2A2A2E dark) with 0.5px border.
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
  const resolvedUrlRef = useRef<string | null>(null);
  const ownedObjectUrlRef = useRef<string | null>(null);

  const setActiveUrl = (nextUrl: string | null) => {
    resolvedUrlRef.current = nextUrl;
    setResolvedUrl(nextUrl);
  };

  useEffect(() => {
    // Synchronously detach previous image before revoking any owned blob URL so a stale
    // <img onError> from the old blob URL can never poison the new src.
    const prevOwned = ownedObjectUrlRef.current;
    ownedObjectUrlRef.current = null;
    setActiveUrl(null);
    setFailed(false);
    if (prevOwned) {
      URL.revokeObjectURL(prevOwned);
    }

    if (!src) {
      return;
    }

    if (src.startsWith('blob:')) {
      setActiveUrl(src);
      return;
    }

    if (src.startsWith('data:')) {
      if (SAFE_RASTER_DATA_URL_RE.test(src)) {
        setActiveUrl(src);
      }
      return;
    }

    const controller = new AbortController();
    let active = true;

    void fetchAuthenticatedBlob(src, controller.signal)
      .then((blob) => {
        if (!active) return;
        if (!blob || blob.size === 0 || !isAllowedRasterImageMime(blob.type)) {
          return;
        }
        const createdObjectUrl = URL.createObjectURL(blob);
        if (!active) {
          URL.revokeObjectURL(createdObjectUrl);
          return;
        }
        ownedObjectUrlRef.current = createdObjectUrl;
        setFailed(false);
        setActiveUrl(createdObjectUrl);
      })
      .catch(() => {
        if (active) {
          setActiveUrl(null);
        }
      });

    return () => {
      active = false;
      controller.abort();
      if (ownedObjectUrlRef.current) {
        const toRevoke = ownedObjectUrlRef.current;
        ownedObjectUrlRef.current = null;
        URL.revokeObjectURL(toRevoke);
      }
    };
  }, [src]);

  const initial = (fallbackText.trim().slice(0, 1) || '?').toUpperCase();

  if (resolvedUrl && !failed) {
    return (
      <img
        key={resolvedUrl}
        src={resolvedUrl}
        alt={alt}
        width={size}
        height={size}
        onError={() => {
          if (resolvedUrlRef.current === resolvedUrl) {
            setFailed(true);
          }
        }}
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
