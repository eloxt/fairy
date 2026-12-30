import { useCallback, useEffect, useMemo, useState } from 'react';
import { Check, Copy, RefreshCw, Search } from 'lucide-react';
import {
  APIError,
  approveAdminUser,
  disableAdminUser,
  generateUserResetCode,
  listAdminUsers,
  rejectAdminUser,
  restoreAdminUser,
} from '../api/client';
import type { AdminGenerateResetCodeResponse, UserDTO, UserRole, UserStatus } from '../api/types';
import { useAuth } from '../auth/AuthProvider';
import { AuthenticatedImage } from '../components/ui/AuthenticatedImage';
import { Button } from '../components/ui/Button';
import { Card, CardRow } from '../components/ui/Card';
import { ConfirmModal } from '../components/ui/ConfirmModal';
import { Input } from '../components/ui/Input';
import { Modal } from '../components/ui/Modal';
import { useToast } from '../components/ui/Toast';
import { useI18n } from '../i18n/I18nProvider';
import { copyTextToClipboard, formatDateTime } from '../utils/format';

type StatusFilter = 'all' | UserStatus;

export interface UsersTabProps {
  onPendingCountChange?: (count: number) => void;
}

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof APIError && err.message) return err.message;
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

export function UsersTab({ onPendingCountChange }: UsersTabProps) {
  const { t, language } = useI18n();
  const { pushToast } = useToast();
  const { user: currentUser } = useAuth();

  const [users, setUsers] = useState<UserDTO[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);

  const [statusFilter, setStatusFilter] = useState<StatusFilter>('all');
  const [searchQuery, setSearchQuery] = useState('');
  const [actionUserId, setActionUserId] = useState<string | null>(null);

  // Disable confirm modal
  const [disableTarget, setDisableTarget] = useState<UserDTO | null>(null);
  const [disabling, setDisabling] = useState(false);

  // Reset password modal
  const [resetModalUser, setResetModalUser] = useState<UserDTO | null>(null);
  const [resetCodeData, setResetCodeData] = useState<AdminGenerateResetCodeResponse | null>(null);
  const [copiedCode, setCopiedCode] = useState(false);

  const syncPendingCount = useCallback(
    (list: UserDTO[]) => {
      const pending = list.filter((u) => u.status === 'pending').length;
      onPendingCountChange?.(pending);
    },
    [onPendingCountChange],
  );

  const loadUsers = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    try {
      const list = await listAdminUsers();
      setUsers(list);
      syncPendingCount(list);
    } catch (err) {
      setLoadError(errorMessage(err, t('common.loadFailed')));
    } finally {
      setLoading(false);
    }
  }, [syncPendingCount, t]);

  useEffect(() => {
    void loadUsers();
  }, [loadUsers]);

  const pendingCount = useMemo(
    () => users.filter((u) => u.status === 'pending').length,
    [users],
  );

  const filteredUsers = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return users.filter((u) => {
      if (statusFilter !== 'all' && u.status !== statusFilter) {
        return false;
      }
      if (!q) return true;
      return (
        (u.nickname || '').toLowerCase().includes(q) ||
        (u.email || '').toLowerCase().includes(q)
      );
    });
  }, [users, statusFilter, searchQuery]);

  const updateUserInList = (updated: UserDTO) => {
    setUsers((prev) => {
      const next = prev.map((u) => (u.id === updated.id ? updated : u));
      syncPendingCount(next);
      return next;
    });
  };

  const handleApprove = async (u: UserDTO) => {
    setActionUserId(u.id);
    try {
      const res = await approveAdminUser(u.id);
      if (res?.user) {
        updateUserInList(res.user);
      } else {
        await loadUsers();
      }
      pushToast(t('users.approvedToast'), 'success');
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setActionUserId(null);
    }
  };

  const handleReject = async (u: UserDTO) => {
    setActionUserId(u.id);
    try {
      const updated = await rejectAdminUser(u.id);
      updateUserInList(updated);
      pushToast(t('users.rejectedToast'), 'success');
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setActionUserId(null);
    }
  };

  const handleRestore = async (u: UserDTO) => {
    setActionUserId(u.id);
    try {
      const updated = await restoreAdminUser(u.id);
      updateUserInList(updated);
      pushToast(t('users.restoredToast'), 'success');
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setActionUserId(null);
    }
  };

  const handleConfirmDisable = async () => {
    if (!disableTarget) return;
    setDisabling(true);
    try {
      const updated = await disableAdminUser(disableTarget.id);
      updateUserInList(updated);
      setDisableTarget(null);
      pushToast(t('users.disabledToast'), 'success');
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setDisabling(false);
    }
  };

  const handleResetPassword = async (u: UserDTO) => {
    setActionUserId(u.id);
    try {
      const res = await generateUserResetCode(u.id);
      setResetModalUser(u);
      setResetCodeData(res);
      setCopiedCode(false);
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setActionUserId(null);
    }
  };

  const handleCopyResetCode = async () => {
    if (!resetCodeData?.code) return;
    const ok = await copyTextToClipboard(resetCodeData.code);
    if (ok) {
      setCopiedCode(true);
      window.setTimeout(() => setCopiedCode(false), 1800);
    }
  };

  const roleLabel = (role: UserRole): string => {
    switch (role) {
      case 'owner':
        return t('users.roleOwner');
      case 'admin':
        return t('users.roleAdmin');
      default:
        return t('users.roleUser');
    }
  };

  // Exception-only status badge: active users show no redundant green badge.
  const renderExceptionStatusBadge = (status: UserStatus) => {
    if (status === 'pending') {
      return (
        <span className="inline-flex items-center gap-1.5 px-2 py-0.5 rounded-full text-[11.5px] font-medium bg-[var(--warning-soft)] text-[var(--warning)]">
          <span className="w-[6px] h-[6px] rounded-full bg-[var(--warning)]" />
          <span>{t('users.pending')}</span>
        </span>
      );
    }
    if (status === 'disabled') {
      return (
        <span className="inline-flex items-center px-2 py-0.5 rounded-full text-[11.5px] font-medium bg-[var(--bg-well)] text-[var(--text-secondary)] border border-[var(--border-subtle)]">
          {t('users.disabled')}
        </span>
      );
    }
    if (status === 'rejected') {
      return (
        <span className="inline-flex items-center px-2 py-0.5 rounded-full text-[11.5px] font-medium bg-[var(--danger-soft)] text-[var(--danger)]">
          {t('users.rejected')}
        </span>
      );
    }
    return <span className="text-[12px] text-[var(--text-muted)]">—</span>;
  };

  const renderActions = (u: UserDTO) => {
    const busy = actionUserId === u.id;
    if (u.status === 'pending') {
      return (
        <div className="flex items-center justify-end gap-1.5">
          <Button variant="primary" loading={busy} onClick={() => void handleApprove(u)}>
            {t('users.approve')}
          </Button>
          <Button variant="secondary" disabled={busy} onClick={() => void handleReject(u)}>
            {t('users.reject')}
          </Button>
        </div>
      );
    }

    if (u.status === 'active') {
      const isOwner = u.role === 'owner';
      const isSelf = Boolean(currentUser?.id && u.id === currentUser.id);
      const disableProtected = isOwner || isSelf;
      const disableTooltip = isOwner
        ? t('users.ownerProtected')
        : isSelf
          ? t('users.selfProtected')
          : undefined;
      return (
        <div className="flex items-center justify-end gap-1.5">
          <Button
            variant="secondary"
            loading={busy}
            onClick={() => void handleResetPassword(u)}
          >
            {t('users.resetPassword')}
          </Button>
          <Button
            variant="ghost"
            disabled={disableProtected || busy}
            title={disableTooltip}
            onClick={() => setDisableTarget(u)}
            className="text-[var(--danger)] hover:bg-[var(--danger-soft)]"
          >
            {t('users.disable')}
          </Button>
        </div>
      );
    }

    return (
      <div className="flex items-center justify-end gap-1.5">
        <Button variant="secondary" loading={busy} onClick={() => void handleRestore(u)}>
          {t('users.restore')}
        </Button>
      </div>
    );
  };

  const filterOptions: Array<{ id: StatusFilter; label: string }> = [
    { id: 'all', label: t('users.all') },
    { id: 'pending', label: t('users.pending') },
    { id: 'active', label: t('users.active') },
    { id: 'disabled', label: t('users.disabled') },
    { id: 'rejected', label: t('users.rejected') },
  ];

  return (
    <div className="space-y-4">
      {/* Status filter pills + keyword search */}
      <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
        <div
          role="tablist"
          aria-label={t('users.colStatus')}
          className="flex items-center gap-1 overflow-x-auto no-scrollbar"
        >
          {filterOptions.map((opt) => {
            const selected = statusFilter === opt.id;
            return (
              <button
                key={opt.id}
                type="button"
                role="tab"
                aria-selected={selected}
                onClick={() => setStatusFilter(opt.id)}
                className={[
                  'shrink-0 h-8 px-3 rounded-[8px] inline-flex items-center gap-1.5 text-[13px] font-medium transition-colors cursor-pointer fairy-focus-ring',
                  selected
                    ? 'bg-[var(--accent-bg)] text-[var(--accent-fg)]'
                    : 'bg-[var(--bg-surface)] text-[var(--text-secondary)] border border-[var(--border-default)] hover:bg-[var(--ink-hover)]',
                ].join(' ')}
              >
                <span>{opt.label}</span>
                {opt.id === 'pending' && pendingCount > 0 && (
                  <span
                    className={[
                      'inline-flex items-center gap-1 text-[11.5px] tnum',
                      selected ? 'text-[var(--accent-fg)]' : 'text-[var(--warning)]',
                    ].join(' ')}
                  >
                    <span
                      className={[
                        'w-[6px] h-[6px] rounded-full',
                        selected ? 'bg-[var(--accent-fg)]' : 'bg-[var(--warning)]',
                      ].join(' ')}
                    />
                    <span>{pendingCount}</span>
                  </span>
                )}
              </button>
            );
          })}
        </div>

        <div className="w-full sm:w-[240px]">
          <Input
            value={searchQuery}
            placeholder={t('users.searchPlaceholder')}
            aria-label={t('users.searchPlaceholder')}
            onChange={(e) => setSearchQuery(e.target.value)}
            rightAdornment={
              <Search size={14} strokeWidth={1.6} className="text-[var(--text-muted)] mr-1" />
            }
          />
        </div>
      </div>

      {/* Loading / Error / Empty */}
      {loading ? (
        <Card>
          <CardRow>
            <span className="text-[13.5px] text-[var(--text-muted)]">{t('common.loading')}</span>
          </CardRow>
        </Card>
      ) : loadError ? (
        <Card>
          <CardRow>
            <div className="flex items-center justify-between gap-3">
              <span className="text-[13.5px] text-[var(--danger)]">{loadError}</span>
              <Button variant="secondary" onClick={() => void loadUsers()}>
                <RefreshCw size={13} strokeWidth={1.6} />
                <span>{t('common.refresh')}</span>
              </Button>
            </div>
          </CardRow>
        </Card>
      ) : filteredUsers.length === 0 ? (
        <Card>
          <CardRow>
            <span className="text-[13.5px] text-[var(--text-muted)]">{t('users.empty')}</span>
          </CardRow>
        </Card>
      ) : (
        <>
          {/* Desktop Table (>= 768px) */}
          <Card className="hidden md:block">
            <div className="overflow-x-auto">
              <table className="w-full border-collapse text-left">
                <thead>
                  <tr className="border-b border-[var(--border-subtle)] text-[11.5px] font-medium text-[var(--text-muted)]">
                    <th className="px-4 py-2.5 font-medium">{t('users.colUser')}</th>
                    <th className="px-3 py-2.5 font-medium">{t('users.colRole')}</th>
                    <th className="px-3 py-2.5 font-medium">{t('users.colStatus')}</th>
                    <th className="px-3 py-2.5 font-medium">{t('users.colCreated')}</th>
                    <th className="px-4 py-2.5 font-medium text-right">{t('users.colActions')}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--border-subtle)]">
                  {filteredUsers.map((u) => (
                    <tr key={u.id} className="hover:bg-[var(--ink-hover)]/40 transition-colors">
                      <td className="px-4 py-3">
                        <div className="flex items-center gap-2.5 min-w-0">
                          <AuthenticatedImage
                            src={u.avatar_url}
                            alt={u.nickname || u.email}
                            fallbackText={u.nickname || u.email}
                            size={32}
                            roundedClass="rounded-full"
                          />
                          <div className="min-w-0">
                            <div className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                              {u.nickname || u.email}
                            </div>
                            <div className="text-[12px] text-[var(--text-muted)] truncate">
                              {u.email}
                            </div>
                            {u.status === 'pending' && u.signup_note && (
                              <div className="text-[11.5px] text-[var(--text-secondary)] truncate mt-0.5">
                                {u.signup_note}
                              </div>
                            )}
                          </div>
                        </div>
                      </td>
                      <td className="px-3 py-3 text-[13px] text-[var(--text-secondary)] whitespace-nowrap">
                        {roleLabel(u.role)}
                      </td>
                      <td className="px-3 py-3 whitespace-nowrap">
                        {renderExceptionStatusBadge(u.status)}
                      </td>
                      <td className="px-3 py-3 text-[12.5px] text-[var(--text-muted)] whitespace-nowrap tnum">
                        {formatDateTime(u.created_at, language)}
                      </td>
                      <td className="px-4 py-3 whitespace-nowrap">{renderActions(u)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </Card>

          {/* Mobile Stacked Cards (< 768px) */}
          <div className="md:hidden space-y-2.5">
            {filteredUsers.map((u) => (
              <Card key={u.id} className="p-3.5 space-y-3">
                <div className="flex items-start justify-between gap-2.5">
                  <div className="flex items-center gap-2.5 min-w-0">
                    <AuthenticatedImage
                      src={u.avatar_url}
                      alt={u.nickname || u.email}
                      fallbackText={u.nickname || u.email}
                      size={32}
                      roundedClass="rounded-full"
                    />
                    <div className="min-w-0">
                      <div className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                        {u.nickname || u.email}
                      </div>
                      <div className="text-[12px] text-[var(--text-muted)] truncate">{u.email}</div>
                    </div>
                  </div>
                  {u.status !== 'active' && renderExceptionStatusBadge(u.status)}
                </div>

                {u.status === 'pending' && u.signup_note && (
                  <div className="text-[12px] text-[var(--text-secondary)] bg-[var(--bg-well)] rounded-[8px] px-2.5 py-1.5">
                    {u.signup_note}
                  </div>
                )}

                <div className="flex items-center justify-between gap-2 text-[12px] text-[var(--text-muted)] pt-1 border-t border-[var(--border-subtle)]">
                  <span>{roleLabel(u.role)}</span>
                  <span className="tnum">{formatDateTime(u.created_at, language)}</span>
                </div>

                <div className="pt-0.5">{renderActions(u)}</div>
              </Card>
            ))}
          </div>
        </>
      )}

      {/* Disable User Destructive Confirm */}
      <ConfirmModal
        open={Boolean(disableTarget)}
        onClose={() => setDisableTarget(null)}
        title={t('users.disableConfirmTitle')}
        description={t('users.disableConfirmDesc').replace(
          '{name}',
          disableTarget?.nickname || disableTarget?.email || '',
        )}
        confirmLabel={t('users.disable')}
        confirmVariant="danger"
        busy={disabling}
        onConfirm={() => void handleConfirmDisable()}
      />

      {/* Reset Password Code Modal (SM 400px) */}
      <Modal
        open={Boolean(resetModalUser && resetCodeData)}
        onClose={() => {
          setResetModalUser(null);
          setResetCodeData(null);
        }}
        title={t('users.resetModalTitle')}
        size="sm"
        closeLabel={t('common.close')}
        footer={
          <div className="w-full flex justify-end">
            <Button
              variant="primary"
              onClick={() => {
                setResetModalUser(null);
                setResetCodeData(null);
              }}
            >
              {t('common.close')}
            </Button>
          </div>
        }
      >
        {resetModalUser && resetCodeData && (
          <div className="space-y-3.5">
            <p className="text-[13px] text-[var(--text-secondary)] leading-relaxed">
              {t('users.resetModalDesc').replace(
                '{name}',
                resetModalUser.nickname || resetModalUser.email,
              )}
            </p>
            <div className="flex items-center justify-between gap-2 px-3.5 py-2.5 rounded-[10px] bg-[var(--bg-well)] border border-[var(--border-default)]">
              <code className="font-mono-code text-[18px] font-semibold tracking-wider text-[var(--text-primary)] select-all tnum">
                {resetCodeData.code}
              </code>
              <Button variant="secondary" onClick={() => void handleCopyResetCode()}>
                {copiedCode ? (
                  <>
                    <Check size={14} strokeWidth={1.7} />
                    <span>{t('common.copied')}</span>
                  </>
                ) : (
                  <>
                    <Copy size={14} strokeWidth={1.6} />
                    <span>{t('common.copy')}</span>
                  </>
                )}
              </Button>
            </div>
            <div className="text-[12px] text-[var(--text-muted)] tnum">
              {t('users.resetExpiresAt').replace(
                '{time}',
                formatDateTime(resetCodeData.expires_at, language),
              )}
            </div>
          </div>
        )}
      </Modal>
    </div>
  );
}
