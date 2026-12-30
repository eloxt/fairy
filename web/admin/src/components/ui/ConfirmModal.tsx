import type { ReactNode } from 'react';
import { useI18n } from '../../i18n/I18nProvider';
import { Button } from './Button';
import type { ButtonVariant } from './Button';
import { Modal } from './Modal';

export interface ConfirmModalProps {
  open: boolean;
  onClose: () => void;
  title: string;
  description: ReactNode;
  confirmLabel?: string;
  confirmVariant?: ButtonVariant;
  onConfirm: () => void;
  leftActionLabel?: string;
  onLeftAction?: () => void;
  busy?: boolean;
}

export function ConfirmModal({
  open,
  onClose,
  title,
  description,
  confirmLabel,
  confirmVariant = 'primary',
  onConfirm,
  leftActionLabel,
  onLeftAction,
  busy = false,
}: ConfirmModalProps) {
  const { t } = useI18n();

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={title}
      size="sm"
      busy={busy}
      closeLabel={t('common.close')}
      footer={
        <>
          <div>
            {leftActionLabel && onLeftAction && (
              <Button variant="secondary" disabled={busy} onClick={onLeftAction}>
                {leftActionLabel}
              </Button>
            )}
          </div>
          <div className="flex items-center gap-2">
            <Button variant="secondary" disabled={busy} onClick={onClose}>
              {t('common.cancel')}
            </Button>
            <Button variant={confirmVariant} loading={busy} onClick={onConfirm}>
              {confirmLabel ?? t('common.confirm')}
            </Button>
          </div>
        </>
      }
    >
      <div className="text-[13.5px] leading-relaxed text-[var(--text-secondary)]">
        {description}
      </div>
    </Modal>
  );
}
