import { createContext, useContext, useEffect, useRef } from 'react';
import type { ReactNode } from 'react';
import { X } from 'lucide-react';

export type ModalSize = 'sm' | 'md' | 'lg' | 'xl';

const MAX_WIDTH_PX: Record<ModalSize, number> = {
  sm: 400,
  md: 480,
  lg: 560,
  xl: 640,
};

const ModalDepthContext = createContext<number>(0);

interface OpenModalEntry {
  id: symbol;
  depth: number;
  order: number;
}

// Tracks open modal instances by nesting depth and open order so pressing Escape closes ONLY
// the top-most modal even when parent & nested child mount in the same React render commit.
const openModalStack: OpenModalEntry[] = [];
let nextModalOrder = 1;

function isTopMostModal(id: symbol | null): boolean {
  if (id === null || openModalStack.length === 0) {
    return false;
  }
  let top = openModalStack[0]!;
  for (let i = 1; i < openModalStack.length; i += 1) {
    const cand = openModalStack[i]!;
    if (cand.depth > top.depth || (cand.depth === top.depth && cand.order > top.order)) {
      top = cand;
    }
  }
  return top.id === id;
}

export interface ModalProps {
  open: boolean;
  onClose: () => void;
  title: string;
  size?: ModalSize;
  busy?: boolean;
  footer?: ReactNode;
  closeLabel?: string;
  children: ReactNode;
}

/**
 * Unified responsive Modal (SM 400 / MD 480 / LG 560 / XL 640) with nested backdrop attenuation
 * (--backdrop on layer 1, --backdrop-nested on layer 2+) and Esc lock during active submissions.
 */
export function Modal({
  open,
  onClose,
  title,
  size = 'md',
  busy = false,
  footer,
  closeLabel = 'Close',
  children,
}: ModalProps) {
  const depth = useContext(ModalDepthContext);
  const nextDepth = depth + 1;
  const modalIdRef = useRef<symbol | null>(null);

  useEffect(() => {
    if (!open) return;
    const id = Symbol('fairy-modal');
    modalIdRef.current = id;
    openModalStack.push({ id, depth: nextDepth, order: nextModalOrder++ });
    return () => {
      const idx = openModalStack.findIndex((entry) => entry.id === id);
      if (idx >= 0) {
        openModalStack.splice(idx, 1);
      }
      if (modalIdRef.current === id) {
        modalIdRef.current = null;
      }
    };
  }, [open, nextDepth]);

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !busy && isTopMostModal(modalIdRef.current)) {
        event.preventDefault();
        event.stopPropagation();
        onClose();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [open, busy, onClose]);

  if (!open) {
    return null;
  }

  const maxWidthPx = MAX_WIDTH_PX[size];
  const backdropColor = depth === 0 ? 'var(--backdrop)' : 'var(--backdrop-nested)';
  const zIndex = 40 + depth * 10;

  return (
    <ModalDepthContext.Provider value={nextDepth}>
      <div
        role="dialog"
        aria-modal="true"
        aria-label={title}
        data-modal-depth={nextDepth}
        className="fixed inset-0 flex items-center justify-center p-3"
        style={{ backgroundColor: backdropColor, zIndex }}
        onMouseDown={(e) => {
          if (e.target === e.currentTarget && !busy) {
            onClose();
          }
        }}
      >
        <div
          className="flex flex-col bg-[var(--bg-surface)] border border-[var(--border-default)] rounded-[14px] shadow-xl overflow-hidden"
          style={{
            width: `min(${maxWidthPx}px, calc(100vw - 24px))`,
            maxHeight: '88dvh',
          }}
        >
          <div className="flex items-center justify-between gap-3 px-4 py-3 border-b border-[var(--border-subtle)] shrink-0">
            <h3 className="text-[15px] font-semibold text-[var(--text-primary)] truncate">
              {title}
            </h3>
            <button
              type="button"
              disabled={busy}
              aria-label={closeLabel}
              onClick={onClose}
              className="inline-flex items-center justify-center w-7 h-7 rounded-[7px] text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--ink-hover)] disabled:opacity-40 cursor-pointer fairy-focus-ring"
            >
              <X size={16} strokeWidth={1.6} />
            </button>
          </div>
          <div className="flex-1 overflow-y-auto px-4 py-4">{children}</div>
          {footer && (
            <div className="flex items-center justify-between gap-2 px-4 py-3 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)] shrink-0">
              {footer}
            </div>
          )}
        </div>
      </div>
    </ModalDepthContext.Provider>
  );
}
