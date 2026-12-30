import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  fetchAuthenticatedBlob,
  getAccessToken,
  registerAuthCallbacks,
  resetApiClientStateForTest,
  setAccessToken,
} from '../api/client';
import { AuthenticatedImage } from '../components/ui/AuthenticatedImage';

describe('AuthenticatedImage raster security, src-change race & blob 401 expiry', () => {
  let blobCounter = 0;
  const createObjectURLMock = vi.fn(() => `blob:img-${++blobCounter}`);
  const revokeObjectURLMock = vi.fn();

  beforeEach(() => {
    blobCounter = 0;
    resetApiClientStateForTest();
    setAccessToken('admin-jwt');
    createObjectURLMock.mockClear();
    revokeObjectURLMock.mockClear();
    Object.defineProperty(URL, 'createObjectURL', {
      configurable: true,
      writable: true,
      value: createObjectURLMock,
    });
    Object.defineProperty(URL, 'revokeObjectURL', {
      configurable: true,
      writable: true,
      value: revokeObjectURLMock,
    });
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('[P1-2] blocks SVG responses and data:image/svg+xml URLs with safe letter fallback', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response('<svg onload="alert(1)"></svg>', {
        status: 200,
        headers: { 'Content-Type': 'image/svg+xml' },
      }),
    );

    const { rerender } = render(
      <AuthenticatedImage
        src="/v1/connectors/oauth-apps/app-1/icon"
        alt="Evil"
        fallbackText="Evil"
        size={32}
      />,
    );

    await waitFor(() => {
      expect(screen.getByText('E')).toBeInTheDocument();
    });
    expect(createObjectURLMock).not.toHaveBeenCalled();

    // Also blocks inline data:image/svg+xml
    rerender(
      <AuthenticatedImage
        src="data:image/svg+xml;base64,PHN2Zz48L3N2Zz4="
        alt="SvgData"
        fallbackText="SvgData"
        size={32}
      />,
    );
    expect(screen.getByText('S')).toBeInTheDocument();
    expect(screen.queryByRole('img')).not.toBeInTheDocument();
  });

  it('[P1-2] switches src ?v=1 -> ?v=2 without stale onError lockout and revokes owned blob URLs', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async () => {
      return new Response(new Uint8Array([137, 80, 78, 71]), {
        status: 200,
        headers: { 'Content-Type': 'image/png' },
      });
    });

    const { rerender, unmount } = render(
      <AuthenticatedImage
        src="/v1/connectors/oauth-apps/app-1/icon?v=1"
        alt="Connector"
        fallbackText="C"
        size={32}
      />,
    );

    const img1 = await screen.findByRole('img', { name: 'Connector' });
    expect(img1).toHaveAttribute('src', 'blob:img-1');

    // Switch src to ?v=2: old blob URL is revoked immediately, new blob renders cleanly
    rerender(
      <AuthenticatedImage
        src="/v1/connectors/oauth-apps/app-1/icon?v=2"
        alt="Connector"
        fallbackText="C"
        size={32}
      />,
    );
    expect(revokeObjectURLMock).toHaveBeenCalledWith('blob:img-1');

    const img2 = await screen.findByRole('img', { name: 'Connector' });
    expect(img2).toHaveAttribute('src', 'blob:img-2');

    // Firing error on an already-current image falls back cleanly; unmount revokes blob:img-2
    unmount();
    expect(revokeObjectURLMock).toHaveBeenCalledWith('blob:img-2');
  });

  it('[P1-2] resets failed state when src updates to a new valid image', async () => {
    let call = 0;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async () => {
      call += 1;
      if (call === 1) {
        return new Response('missing', { status: 404 });
      }
      return new Response(new Uint8Array([137, 80, 78, 71]), {
        status: 200,
        headers: { 'Content-Type': 'image/png' },
      });
    });

    const { rerender } = render(
      <AuthenticatedImage
        src="/v1/connectors/oauth-apps/app-1/icon?v=1"
        alt="Logo"
        fallbackText="L"
        size={32}
      />,
    );

    await waitFor(() => {
      expect(screen.getByText('L')).toBeInTheDocument();
    });

    rerender(
      <AuthenticatedImage
        src="/v1/connectors/oauth-apps/app-1/icon?v=2"
        alt="Logo"
        fallbackText="L"
        size={32}
      />,
    );
    const img = await screen.findByRole('img', { name: 'Logo' });
    expect(img).toHaveAttribute('src', 'blob:img-1');
    fireEvent.error(img);
    expect(screen.getByText('L')).toBeInTheDocument();
  });

  it('[P2-5] notifies sessionExpiredListener and clears token when blob fetch 401 refresh fails', async () => {
    const expiredSpy = vi.fn();
    const unsub = registerAuthCallbacks({ onSessionExpired: expiredSpy });

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/auth/refresh') {
        return new Response(JSON.stringify({ error: { code: 'UNAUTHORIZED', message: 'expired' } }), {
          status: 401,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      return new Response('unauthorized', { status: 401 });
    });

    try {
      const result = await fetchAuthenticatedBlob('/v1/connectors/oauth-apps/app-1/icon');
      expect(result).toBeNull();
      expect(expiredSpy).toHaveBeenCalledTimes(1);
      expect(getAccessToken()).toBeNull();
    } finally {
      unsub();
    }
  });
});
