import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useMemo,
  useRef,
  useState,
} from 'react';
import type { ChangeEvent, DragEvent, KeyboardEvent } from 'react';
import {
  AlertCircle,
  BookOpen,
  ChevronDown,
  ChevronRight,
  Download,
  FileCode2,
  FileSpreadsheet,
  Info,
  Pencil,
  Plus,
  Trash2,
  Upload,
} from 'lucide-react';
import {
  APIError,
  createAdminSkill,
  deleteAdminSkill,
  exportAdminSkillZip,
  getAdminSkill,
  importAdminSkill,
  listAdminSkills,
  updateAdminSkill,
} from '../api/client';
import type {
  SkillAssetDTO,
  SkillDetailDTO,
  SkillFileDTO,
  SkillSummaryDTO,
} from '../api/types';
import { Button } from '../components/ui/Button';
import { Card, CardRow } from '../components/ui/Card';
import { ConfirmModal } from '../components/ui/ConfirmModal';
import { Input } from '../components/ui/Input';
import { Modal } from '../components/ui/Modal';
import { Switch } from '../components/ui/Switch';
import { useToast } from '../components/ui/Toast';
import { useI18n } from '../i18n/I18nProvider';
import type { MessageKey } from '../i18n/messages';

const MAX_PACKAGE_BYTES = 20 * 1024 * 1024; // 20 MB
const MAX_NAME_LEN = 128;
const MAX_SLUG_LEN = 64;
const MIN_DESC_LEN = 10;
const MAX_DESC_LEN = 1024;
const MAX_CONTENT_LEN = 60000;
const MAX_COMPANION_FILES = 20;
const MAX_COMPANION_FILE_BYTES = 256 * 1024;
const MAX_COMPANION_FILE_CHARS = 60000;
const SLUG_RE = /^[a-z0-9][a-z0-9._-]{0,63}$/;

const ALLOWED_IMPORT_EXTS = ['.md', '.markdown', '.zip', '.skill'];

export interface SkillsTabHandle {
  openImport: (initialFile?: File) => void;
  openCreate: () => void;
}

export interface SkillsHeaderActionsProps {
  onImport: () => void;
  onCreate: () => void;
}

export function SkillsHeaderActions({ onImport, onCreate }: SkillsHeaderActionsProps) {
  const { t } = useI18n();
  return (
    <div className="flex items-center gap-2 shrink-0">
      <Button variant="secondary" onClick={onImport}>
        <Upload size={14} strokeWidth={1.6} />
        <span>{t('skills.importButton')}</span>
      </Button>
      <Button variant="primary" onClick={onCreate}>
        <Plus size={14} strokeWidth={1.6} />
        <span>{t('skills.createButton')}</span>
      </Button>
    </div>
  );
}

type Translator = (key: MessageKey) => string;

function tf(
  t: Translator,
  key: MessageKey,
  vars?: Record<string, string | number>,
): string {
  let out = t(key);
  if (vars) {
    for (const [k, v] of Object.entries(vars)) {
      out = out.split(`{${k}}`).join(String(v));
    }
  }
  return out;
}

const ERROR_CODE_KEY_MAP: Record<string, MessageKey> = {
  skill_package_too_large: 'skills.err.skill_package_too_large',
  skill_uncompressed_too_large: 'skills.err.skill_uncompressed_too_large',
  skill_too_many_entries: 'skills.err.skill_too_many_entries',
  skill_missing_entrypoint: 'skills.err.skill_missing_entrypoint',
  skill_invalid_frontmatter: 'skills.err.skill_invalid_frontmatter',
  skill_content_invalid: 'skills.err.skill_content_invalid',
  skill_companion_file_invalid: 'skills.err.skill_companion_file_invalid',
  skill_asset_invalid: 'skills.err.skill_asset_invalid',
  skill_executable_forbidden: 'skills.err.skill_executable_forbidden',
  skill_unsafe_archive_entry: 'skills.err.skill_unsafe_archive_entry',
  skill_missing_referenced_file: 'skills.err.skill_missing_referenced_file',
  skill_contains_credentials: 'skills.err.skill_contains_credentials',
  global_skill_readonly: 'skills.err.global_skill_readonly',
  skill_slug_conflict: 'skills.err.skill_slug_conflict',
  conflict: 'skills.err.conflict',
  ERR_CONFLICT: 'skills.err.conflict',
  ERR_NOT_FOUND: 'skills.err.not_found',
};

const ADAPTATION_HINT_KEY_MAP: Record<string, MessageKey> = {
  contains_local_scripts: 'skills.hint.contains_local_scripts',
  contains_host_paths: 'skills.hint.contains_host_paths',
  contains_package_install_commands: 'skills.hint.contains_package_install_commands',
};

function countRunes(value: string): number {
  return Array.from(value).length;
}

function byteLengthUTF8(value: string): number {
  return new TextEncoder().encode(value).length;
}

function normalizePathKey(path: string): string {
  return path.trim().toLowerCase();
}

function isCompanionFileOversized(content: string): boolean {
  return (
    byteLengthUTF8(content) > MAX_COMPANION_FILE_BYTES ||
    countRunes(content) > MAX_COMPANION_FILE_CHARS
  );
}

function extractAdaptationHints(detail: SkillDetailDTO): string[] {
  if (Array.isArray(detail.adaptation_hints) && detail.adaptation_hints.length > 0) {
    return detail.adaptation_hints;
  }
  if (
    Array.isArray(detail.frontmatter_meta?.adaptation_hints) &&
    detail.frontmatter_meta.adaptation_hints.length > 0
  ) {
    return detail.frontmatter_meta.adaptation_hints;
  }
  return [];
}

function toSkillSummary(detail: SkillDetailDTO): SkillSummaryDTO {
  const hints = extractAdaptationHints(detail);
  return {
    id: detail.id,
    scope: detail.scope,
    bot_id: detail.bot_id,
    slug: detail.slug,
    name: detail.name,
    description: detail.description,
    file_count:
      typeof detail.file_count === 'number'
        ? detail.file_count
        : Array.isArray(detail.files)
          ? detail.files.length
          : 0,
    asset_count:
      typeof detail.asset_count === 'number'
        ? detail.asset_count
        : Array.isArray(detail.assets)
          ? detail.assets.length
          : 0,
    is_enabled: detail.is_enabled,
    sort_order: detail.sort_order,
    version: detail.version,
    adaptation_hints: hints.length > 0 ? hints : undefined,
    created_by: detail.created_by,
    created_at: detail.created_at,
    updated_at: detail.updated_at,
  };
}

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

function hasAllowedImportExt(filename: string): boolean {
  const lower = filename.trim().toLowerCase();
  return ALLOWED_IMPORT_EXTS.some((ext) => lower.endsWith(ext));
}

export function formatSkillError(err: unknown, t: Translator): string {
  if (err instanceof APIError) {
    const mapped = ERROR_CODE_KEY_MAP[err.code];
    if (mapped) return t(mapped);
    if (err.status === 413) return t('skills.err.skill_package_too_large');
    if (err.status === 404) return t('skills.err.not_found');
    if (err.status === 409) return t('skills.err.conflict');
    return err.message || t('common.saveFailed');
  }
  if (err instanceof TypeError) {
    return t('auth.networkError');
  }
  if (err instanceof Error && err.message) {
    if (/failed to fetch|networkerror|load failed|fetch failed/i.test(err.message)) {
      return t('auth.networkError');
    }
    return err.message;
  }
  return t('common.saveFailed');
}

function extractConflictDetails(details: unknown): {
  slug?: string;
  existing_name?: string;
  current_version?: number;
} {
  if (!details || typeof details !== 'object') return {};
  const d = details as Record<string, unknown>;
  return {
    slug: typeof d.slug === 'string' ? d.slug : undefined,
    existing_name:
      typeof d.existing_name === 'string'
        ? d.existing_name
        : typeof d.name === 'string'
          ? d.name
          : undefined,
    current_version:
      typeof d.current_version === 'number'
        ? d.current_version
        : typeof d.version === 'number'
          ? d.version
          : undefined,
  };
}

function triggerBlobDownload(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

interface AdaptationHintsBannerProps {
  hints: string[];
  t: Translator;
}

function AdaptationHintsBanner({ hints, t }: AdaptationHintsBannerProps) {
  const messages = hints
    .map((h) => {
      const key = ADAPTATION_HINT_KEY_MAP[h];
      return key ? t(key) : null;
    })
    .filter((m): m is string => m !== null);

  if (messages.length === 0) return null;

  return (
    <div
      role="note"
      className="bg-[var(--bg-well)] border border-[var(--border-subtle)] rounded-[8px] px-3 py-2 flex items-start gap-2 text-[12px] text-[var(--text-secondary)]"
    >
      <Info size={14} strokeWidth={1.6} className="shrink-0 mt-0.5 text-[var(--text-muted)]" />
      {messages.length === 1 ? (
        <span className="leading-relaxed">{messages[0]}</span>
      ) : (
        <ul className="list-disc pl-4 space-y-0.5 leading-relaxed">
          {messages.map((msg, idx) => (
            <li key={idx}>{msg}</li>
          ))}
        </ul>
      )}
    </div>
  );
}

interface EditorDraft {
  mode: 'create' | 'edit';
  id?: string;
  version: number;
  name: string;
  slug: string;
  description: string;
  content: string;
  files: SkillFileDTO[];
  assets: SkillAssetDTO[];
  originalFilePaths: string[];
  excludeFilePaths: string[];
  deleteAssetPaths: string[];
  adaptationHints: string[];
}

function emptyCreateDraft(): EditorDraft {
  return {
    mode: 'create',
    version: 1,
    name: '',
    slug: '',
    description: '',
    content: '',
    files: [],
    assets: [],
    originalFilePaths: [],
    excludeFilePaths: [],
    deleteAssetPaths: [],
    adaptationHints: [],
  };
}

function draftFromDetail(detail: SkillDetailDTO): EditorDraft {
  const files = Array.isArray(detail.files)
    ? detail.files.map((f) => ({ ...f }))
    : [];
  const assets = Array.isArray(detail.assets)
    ? detail.assets.map((a) => ({ ...a }))
    : [];
  return {
    mode: 'edit',
    id: detail.id,
    version: detail.version,
    name: detail.name,
    slug: detail.slug,
    description: detail.description,
    content: detail.content,
    files,
    assets,
    originalFilePaths: files.map((f) => f.file_path),
    excludeFilePaths: [],
    deleteAssetPaths: [],
    adaptationHints: extractAdaptationHints(detail),
  };
}

function placeholderEditDraft(skill: SkillSummaryDTO): EditorDraft {
  return {
    mode: 'edit',
    id: skill.id,
    version: skill.version,
    name: skill.name,
    slug: skill.slug,
    description: skill.description,
    content: '',
    files: [],
    assets: [],
    originalFilePaths: [],
    excludeFilePaths: [],
    deleteAssetPaths: [],
    adaptationHints: skill.adaptation_hints ?? [],
  };
}

export const SkillsTab = forwardRef<SkillsTabHandle>(function SkillsTab(_props, ref) {
  const { t } = useI18n();
  const { pushToast } = useToast();

  const [skills, setSkills] = useState<SkillSummaryDTO[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);

  // Full-card drag-and-drop overlay state
  const dragDepthRef = useRef(0);
  const [cardDragActive, setCardDragActive] = useState(false);

  // Optimistic toggle tracking (synchronous ref + reactive state)
  const togglingIdsRef = useRef<Set<string>>(new Set());
  const [togglingIds, setTogglingIds] = useState<Record<string, boolean>>({});
  const [exportingId, setExportingId] = useState<string | null>(null);

  // Import modal state
  const [importOpen, setImportOpen] = useState(false);
  const [importFile, setImportFile] = useState<File | null>(null);
  const [importEnabled, setImportEnabled] = useState(true);
  const [importBusy, setImportBusy] = useState(false);
  const [importError, setImportError] = useState<string | null>(null);
  const importDragDepthRef = useRef(0);
  const [importDropHover, setImportDropHover] = useState(false);
  const importFileInputRef = useRef<HTMLInputElement | null>(null);
  const [overwriteConflict, setOverwriteConflict] = useState<{
    slug: string;
    existingName: string;
  } | null>(null);

  // Create / Edit modal state + async fetch race guard
  const editAbortRef = useRef<AbortController | null>(null);
  const editRequestSeqRef = useRef(0);
  const [editorOpen, setEditorOpen] = useState(false);
  const [editorLoading, setEditorLoading] = useState(false);
  const [editorSaving, setEditorSaving] = useState(false);
  const [editorError, setEditorError] = useState<string | null>(null);
  const [draft, setDraft] = useState<EditorDraft>(() => emptyCreateDraft());
  const [companionExpanded, setCompanionExpanded] = useState(false);
  const [expandedFilePaths, setExpandedFilePaths] = useState<Record<string, boolean>>({});
  const [addingFile, setAddingFile] = useState(false);
  const [newFilePath, setNewFilePath] = useState('');
  const [newFileContent, setNewFileContent] = useState('');
  const [newFileError, setNewFileError] = useState<string | null>(null);
  const localTextFileInputRef = useRef<HTMLInputElement | null>(null);

  // 409 optimistic lock conflict modal state (reuses SystemTab pattern)
  const [conflictVersion, setConflictVersion] = useState<number | null>(null);
  const [rebasedFromVersion, setRebasedFromVersion] = useState<number | null>(null);
  const [pullingLatest, setPullingLatest] = useState(false);

  // Delete confirmation modal state
  const [deleteTarget, setDeleteTarget] = useState<SkillSummaryDTO | null>(null);
  const [deleting, setDeleting] = useState(false);

  const fetchSkills = useCallback(async (signal?: AbortSignal) => {
    setLoadError(null);
    try {
      const items = await listAdminSkills(signal);
      setSkills(items);
    } catch (err) {
      if ((err as { name?: string })?.name === 'AbortError') return;
      setLoadError(formatSkillError(err, t));
    } finally {
      setLoading(false);
    }
  }, [t]);

  useEffect(() => {
    const controller = new AbortController();
    void fetchSkills(controller.signal);
    return () => controller.abort();
  }, [fetchSkills]);

  useEffect(() => {
    return () => {
      editAbortRef.current?.abort();
      editAbortRef.current = null;
    };
  }, []);

  const cancelPendingEditFetch = useCallback(() => {
    editRequestSeqRef.current += 1;
    editAbortRef.current?.abort();
    editAbortRef.current = null;
  }, []);

  // --- Optimistic Switch toggle ---
  const handleToggleEnabled = async (skill: SkillSummaryDTO, nextEnabled: boolean) => {
    if (togglingIdsRef.current.has(skill.id)) return;
    togglingIdsRef.current.add(skill.id);
    setTogglingIds((prev) => ({ ...prev, [skill.id]: true }));
    setSkills((prev) =>
      prev.map((item) => (item.id === skill.id ? { ...item, is_enabled: nextEnabled } : item)),
    );
    try {
      const updated = await updateAdminSkill(skill.id, {
        expected_version: skill.version,
        is_enabled: nextEnabled,
      });
      const summary = toSkillSummary(updated);
      setSkills((prev) => prev.map((item) => (item.id === skill.id ? summary : item)));
      pushToast(
        tf(
          t,
          nextEnabled ? 'skills.toggledEnabledToast' : 'skills.toggledDisabledToast',
          { name: skill.name },
        ),
        'success',
      );
    } catch (err) {
      // Rollback optimistic update on failure
      setSkills((prev) =>
        prev.map((item) =>
          item.id === skill.id ? { ...item, is_enabled: skill.is_enabled } : item,
        ),
      );
      pushToast(formatSkillError(err, t), 'danger');
    } finally {
      togglingIdsRef.current.delete(skill.id);
      setTogglingIds((prev) => {
        const next = { ...prev };
        delete next[skill.id];
        return next;
      });
    }
  };

  // --- Authenticated .zip Export ---
  const handleExport = async (skillId: string, slug: string) => {
    if (exportingId) return;
    setExportingId(skillId);
    try {
      const { blob, filename } = await exportAdminSkillZip(skillId, slug);
      triggerBlobDownload(blob, filename);
      pushToast(tf(t, 'skills.exportSuccess', { filename }), 'success');
    } catch (err) {
      pushToast(formatSkillError(err, t), 'danger');
    } finally {
      setExportingId(null);
    }
  };

  // --- Import modal & full-card drop helpers ---
  const validateCandidateFile = useCallback(
    (file: File): string | null => {
      if (!hasAllowedImportExt(file.name)) {
        return t('skills.err.unsupportedFile');
      }
      if (file.size > MAX_PACKAGE_BYTES) {
        return t('skills.err.skill_package_too_large');
      }
      return null;
    },
    [t],
  );

  const openImportModal = useCallback(
    (initialFile?: File) => {
      importDragDepthRef.current = 0;
      setImportDropHover(false);
      setImportError(null);
      setOverwriteConflict(null);
      setImportEnabled(true);
      if (initialFile) {
        const validationErr = validateCandidateFile(initialFile);
        if (validationErr) {
          setImportFile(null);
          setImportError(validationErr);
        } else {
          setImportFile(initialFile);
        }
      } else {
        setImportFile(null);
      }
      setImportOpen(true);
    },
    [validateCandidateFile],
  );

  const handleCardDragEnter = (e: DragEvent<HTMLDivElement>) => {
    e.preventDefault();
    e.stopPropagation();
    dragDepthRef.current += 1;
    if (e.dataTransfer?.types?.includes('Files')) {
      setCardDragActive(true);
    }
  };

  const handleCardDragOver = (e: DragEvent<HTMLDivElement>) => {
    e.preventDefault();
    e.stopPropagation();
  };

  const handleCardDragLeave = (e: DragEvent<HTMLDivElement>) => {
    e.preventDefault();
    e.stopPropagation();
    dragDepthRef.current = Math.max(0, dragDepthRef.current - 1);
    if (dragDepthRef.current === 0) {
      setCardDragActive(false);
    }
  };

  const handleCardDrop = (e: DragEvent<HTMLDivElement>) => {
    e.preventDefault();
    e.stopPropagation();
    dragDepthRef.current = 0;
    setCardDragActive(false);
    const file = e.dataTransfer?.files?.[0];
    if (!file) return;
    openImportModal(file);
  };

  const handleSelectImportFile = (file: File | null) => {
    setImportError(null);
    setOverwriteConflict(null);
    if (!file) return;
    const err = validateCandidateFile(file);
    if (err) {
      setImportFile(null);
      setImportError(err);
      return;
    }
    setImportFile(file);
  };

  const handleImportInputChange = (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0] ?? null;
    handleSelectImportFile(file);
    e.target.value = '';
  };

  const submitImport = async (overwrite: boolean) => {
    if (!importFile) return;
    setImportBusy(true);
    setImportError(null);
    try {
      const created = await importAdminSkill(importFile, {
        overwrite,
        is_enabled: importEnabled,
      });
      setOverwriteConflict(null);
      importDragDepthRef.current = 0;
      setImportDropHover(false);
      setImportOpen(false);
      setImportFile(null);
      await fetchSkills();
      pushToast(tf(t, 'skills.importSuccess', { name: created.name }), 'success');

      const hints = extractAdaptationHints(created);
      const hintMessages = Array.from(new Set(hints))
        .map((hint) => {
          const key = ADAPTATION_HINT_KEY_MAP[hint];
          return key ? t(key) : null;
        })
        .filter((msg): msg is string => msg !== null);
      if (hintMessages.length > 0) {
        pushToast(hintMessages.join(' '), 'info');
      }
    } catch (err) {
      if (
        !overwrite &&
        err instanceof APIError &&
        err.status === 409 &&
        err.code === 'skill_slug_conflict'
      ) {
        const info = extractConflictDetails(err.details);
        setOverwriteConflict({
          slug: info.slug ?? importFile.name.replace(/\.(md|markdown|zip|skill)$/i, ''),
          existingName: info.existing_name ?? info.slug ?? '',
        });
      } else {
        setOverwriteConflict(null);
        setImportError(formatSkillError(err, t));
      }
    } finally {
      setImportBusy(false);
    }
  };

  // --- Create / Edit modal helpers ---
  const closeEditorModal = useCallback(() => {
    if (editorSaving) return;
    cancelPendingEditFetch();
    setEditorLoading(false);
    setEditorOpen(false);
    setEditorError(null);
    setConflictVersion(null);
  }, [editorSaving, cancelPendingEditFetch]);

  const openCreateModal = useCallback(() => {
    cancelPendingEditFetch();
    setEditorError(null);
    setConflictVersion(null);
    setRebasedFromVersion(null);
    setExpandedFilePaths({});
    setAddingFile(false);
    setNewFilePath('');
    setNewFileContent('');
    setNewFileError(null);
    setDraft(emptyCreateDraft());
    setCompanionExpanded(false);
    setEditorLoading(false);
    setEditorOpen(true);
  }, [cancelPendingEditFetch]);

  useImperativeHandle(
    ref,
    () => ({
      openImport: openImportModal,
      openCreate: openCreateModal,
    }),
    [openImportModal, openCreateModal],
  );

  const openEditModal = async (skill: SkillSummaryDTO) => {
    cancelPendingEditFetch();
    const controller = new AbortController();
    editAbortRef.current = controller;
    const reqSeq = editRequestSeqRef.current;

    setEditorError(null);
    setConflictVersion(null);
    setRebasedFromVersion(null);
    setExpandedFilePaths({});
    setAddingFile(false);
    setNewFilePath('');
    setNewFileContent('');
    setNewFileError(null);
    setDraft(placeholderEditDraft(skill));
    setCompanionExpanded(false);
    setEditorLoading(true);
    setEditorOpen(true);
    try {
      const detail = await getAdminSkill(skill.id, controller.signal);
      if (reqSeq !== editRequestSeqRef.current || controller.signal.aborted) {
        return;
      }
      const nextDraft = draftFromDetail(detail);
      setDraft(nextDraft);
      const hasCompanions =
        nextDraft.files.length > 0 ||
        nextDraft.assets.length > 0 ||
        nextDraft.adaptationHints.length > 0;
      setCompanionExpanded(hasCompanions);
    } catch (err) {
      if (
        reqSeq !== editRequestSeqRef.current ||
        controller.signal.aborted ||
        (err as { name?: string })?.name === 'AbortError'
      ) {
        return;
      }
      setEditorOpen(false);
      pushToast(formatSkillError(err, t), 'danger');
    } finally {
      if (reqSeq === editRequestSeqRef.current) {
        if (editAbortRef.current === controller) {
          editAbortRef.current = null;
        }
        setEditorLoading(false);
      }
    }
  };

  const nameLen = useMemo(() => countRunes(draft.name.trim()), [draft.name]);
  const slugTrimmed = useMemo(() => draft.slug.trim(), [draft.slug]);
  const slugLen = useMemo(() => countRunes(slugTrimmed), [slugTrimmed]);
  const descLen = useMemo(() => countRunes(draft.description.trim()), [draft.description]);
  const contentLen = useMemo(() => countRunes(draft.content), [draft.content]);

  const excludedFileKeySet = useMemo(
    () => new Set(draft.excludeFilePaths.map(normalizePathKey)),
    [draft.excludeFilePaths],
  );
  const deletedAssetKeySet = useMemo(
    () => new Set(draft.deleteAssetPaths.map(normalizePathKey)),
    [draft.deleteAssetPaths],
  );
  const originalFileKeySet = useMemo(
    () => new Set(draft.originalFilePaths.map(normalizePathKey)),
    [draft.originalFilePaths],
  );

  const anyCompanionOversized = useMemo(
    () =>
      draft.files.some(
        (f) =>
          !excludedFileKeySet.has(normalizePathKey(f.file_path)) &&
          isCompanionFileOversized(f.content),
      ),
    [draft.files, excludedFileKeySet],
  );

  const nameTooLong = nameLen > MAX_NAME_LEN;
  const slugInvalid =
    slugTrimmed.length > 0 && (slugLen > MAX_SLUG_LEN || !SLUG_RE.test(slugTrimmed));
  const descInvalid =
    draft.description.length > 0 && (descLen < MIN_DESC_LEN || descLen > MAX_DESC_LEN);
  const contentInvalid = contentLen > MAX_CONTENT_LEN;
  const canSubmitEditor =
    !editorLoading &&
    !editorSaving &&
    nameLen >= 1 &&
    !nameTooLong &&
    !slugInvalid &&
    descLen >= MIN_DESC_LEN &&
    descLen <= MAX_DESC_LEN &&
    draft.content.trim().length > 0 &&
    !contentInvalid &&
    !anyCompanionOversized;

  const activeCompanionFilesCount = useMemo(() => {
    const activeFiles = draft.files.filter(
      (f) => !excludedFileKeySet.has(normalizePathKey(f.file_path)),
    ).length;
    const activeAssets = draft.assets.filter(
      (a) => !deletedAssetKeySet.has(normalizePathKey(a.path)),
    ).length;
    return activeFiles + activeAssets;
  }, [draft.files, draft.assets, excludedFileKeySet, deletedAssetKeySet]);

  const handleLoadLocalTextFile = (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    e.target.value = '';
    if (!file) return;
    if (file.size > MAX_COMPANION_FILE_BYTES) {
      setNewFileError(t('skills.companionLimitError'));
      return;
    }
    const reader = new FileReader();
    reader.onload = () => {
      const text = typeof reader.result === 'string' ? reader.result : '';
      if (countRunes(text) > MAX_COMPANION_FILE_CHARS) {
        setNewFileError(t('skills.companionLimitError'));
        return;
      }
      setNewFileError(null);
      setNewFileContent(text);
      if (!newFilePath.trim()) {
        setNewFilePath(`references/${file.name}`);
      }
    };
    reader.readAsText(file);
  };

  const handleAddCompanionFile = () => {
    const cleanedPath = newFilePath.trim().replace(/^\/+/, '');
    if (!cleanedPath || cleanedPath.includes('..') || cleanedPath.includes('\\')) {
      setNewFileError(t('skills.companionPathRequired'));
      return;
    }
    const cleanedKey = normalizePathKey(cleanedPath);
    const remainingTextFiles = draft.files.filter(
      (f) =>
        !excludedFileKeySet.has(normalizePathKey(f.file_path)) &&
        normalizePathKey(f.file_path) !== cleanedKey,
    );
    if (remainingTextFiles.length >= MAX_COMPANION_FILES) {
      setNewFileError(t('skills.companionLimitError'));
      return;
    }
    if (isCompanionFileOversized(newFileContent)) {
      setNewFileError(t('skills.companionLimitError'));
      return;
    }

    setDraft((prev) => {
      const nextFiles = prev.files.filter(
        (f) => normalizePathKey(f.file_path) !== cleanedKey,
      );
      nextFiles.push({
        file_path: cleanedPath,
        content: newFileContent,
        size_bytes: byteLengthUTF8(newFileContent),
      });
      return {
        ...prev,
        files: nextFiles,
        excludeFilePaths: prev.excludeFilePaths.filter(
          (p) => normalizePathKey(p) !== cleanedKey,
        ),
      };
    });
    setAddingFile(false);
    setNewFilePath('');
    setNewFileContent('');
    setNewFileError(null);
  };

  const handleToggleRemoveTextFile = (filePath: string) => {
    const targetKey = normalizePathKey(filePath);
    if (draft.mode === 'create' || !originalFileKeySet.has(targetKey)) {
      setDraft((prev) => ({
        ...prev,
        files: prev.files.filter((f) => normalizePathKey(f.file_path) !== targetKey),
      }));
      return;
    }
    setDraft((prev) => {
      const exists = prev.excludeFilePaths.some((p) => normalizePathKey(p) === targetKey);
      const canonicalPath =
        prev.originalFilePaths.find((p) => normalizePathKey(p) === targetKey) ?? filePath;
      return {
        ...prev,
        excludeFilePaths: exists
          ? prev.excludeFilePaths.filter((p) => normalizePathKey(p) !== targetKey)
          : [...prev.excludeFilePaths, canonicalPath],
      };
    });
  };

  const handleToggleRemoveAsset = (assetPath: string) => {
    const targetKey = normalizePathKey(assetPath);
    setDraft((prev) => {
      const exists = prev.deleteAssetPaths.some((p) => normalizePathKey(p) === targetKey);
      return {
        ...prev,
        deleteAssetPaths: exists
          ? prev.deleteAssetPaths.filter((p) => normalizePathKey(p) !== targetKey)
          : [...prev.deleteAssetPaths, assetPath],
      };
    });
  };

  const handleSaveEditor = async () => {
    if (!canSubmitEditor) return;
    setEditorSaving(true);
    setEditorError(null);
    try {
      const activeFiles = draft.files
        .filter((f) => !excludedFileKeySet.has(normalizePathKey(f.file_path)))
        .map((f) => ({ file_path: f.file_path, content: f.content }));

      if (draft.mode === 'create') {
        const created = await createAdminSkill({
          name: draft.name.trim(),
          slug: slugTrimmed || undefined,
          description: draft.description.trim(),
          content: draft.content,
          files: activeFiles.length > 0 ? activeFiles : undefined,
        });
        setEditorOpen(false);
        await fetchSkills();
        pushToast(tf(t, 'skills.createdToast', { name: created.name }), 'success');
      } else if (draft.id) {
        const updated = await updateAdminSkill(draft.id, {
          expected_version: draft.version,
          name: draft.name.trim(),
          slug: slugTrimmed || undefined,
          description: draft.description.trim(),
          content: draft.content,
          files: activeFiles,
          exclude_file_paths:
            draft.excludeFilePaths.length > 0 ? draft.excludeFilePaths : undefined,
          delete_asset_paths:
            draft.deleteAssetPaths.length > 0 ? draft.deleteAssetPaths : undefined,
        });
        setEditorOpen(false);
        setRebasedFromVersion(null);
        await fetchSkills();
        pushToast(tf(t, 'skills.updatedToast', { name: updated.name }), 'success');
      }
    } catch (err) {
      if (
        err instanceof APIError &&
        err.status === 409 &&
        err.code !== 'skill_slug_conflict'
      ) {
        const info = extractConflictDetails(err.details);
        setConflictVersion(info.current_version ?? draft.version + 1);
      } else {
        setEditorError(formatSkillError(err, t));
      }
    } finally {
      setEditorSaving(false);
    }
  };

  const handleEditorKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter' && conflictVersion === null) {
      e.preventDefault();
      void handleSaveEditor();
    }
  };

  const handlePullLatestSkill = async () => {
    if (!draft.id) return;
    setPullingLatest(true);
    try {
      const latest = await getAdminSkill(draft.id);
      const nextDraft = draftFromDetail(latest);
      setDraft(nextDraft);
      setExpandedFilePaths({});
      setAddingFile(false);
      setNewFilePath('');
      setNewFileContent('');
      setNewFileError(null);
      setCompanionExpanded(
        nextDraft.files.length > 0 ||
          nextDraft.assets.length > 0 ||
          nextDraft.adaptationHints.length > 0,
      );
      setConflictVersion(null);
      setRebasedFromVersion(null);
      setEditorError(null);
      pushToast(tf(t, 'skills.conflictPulledToast', { version: latest.version }), 'info');
    } catch (err) {
      pushToast(formatSkillError(err, t), 'danger');
    } finally {
      setPullingLatest(false);
    }
  };

  // --- Delete confirmation ---
  const handleConfirmDelete = async () => {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      await deleteAdminSkill(deleteTarget.id);
      const deletedName = deleteTarget.name;
      setDeleteTarget(null);
      await fetchSkills();
      pushToast(tf(t, 'skills.deletedToast', { name: deletedName }), 'success');
    } catch (err) {
      pushToast(formatSkillError(err, t), 'danger');
    } finally {
      setDeleting(false);
    }
  };

  return (
    <div className="space-y-4">
      <section className="space-y-2.5">
        <p className="text-[12px] text-[var(--text-muted)] px-0.5 leading-relaxed">
          {t('skills.scopeHint')}
        </p>

        {loadError && (
          <div className="flex items-center justify-between gap-2 px-3.5 py-2.5 rounded-[10px] bg-[var(--danger-soft)] text-[var(--danger)] text-[13px]">
            <div className="flex items-center gap-2 min-w-0">
              <AlertCircle size={15} strokeWidth={1.6} className="shrink-0" />
              <span className="truncate">{loadError}</span>
            </div>
            <Button variant="secondary" onClick={() => void fetchSkills()}>
              {t('common.refresh')}
            </Button>
          </div>
        )}

        <div
          className="relative"
          onDragEnter={handleCardDragEnter}
          onDragOver={handleCardDragOver}
          onDragLeave={handleCardDragLeave}
          onDrop={handleCardDrop}
        >
          {loading ? (
            <Card className="p-8 text-center text-[13px] text-[var(--text-muted)]">
              {t('common.loading')}
            </Card>
          ) : skills.length === 0 ? (
            <Card className="p-8 text-center">
              <div className="flex flex-col items-center gap-2.5">
                <BookOpen size={24} strokeWidth={1.6} className="text-[var(--text-muted)]" />
                <div className="text-[14px] font-medium text-[var(--text-primary)]">
                  {t('skills.emptyTitle')}
                </div>
                <p className="text-[12.5px] text-[var(--text-muted)] max-w-[380px]">
                  {t('skills.emptyDesc')}
                </p>
                <div className="flex items-center gap-2 pt-2">
                  <Button variant="secondary" onClick={() => openImportModal()}>
                    <Upload size={14} strokeWidth={1.6} />
                    <span>{t('skills.importButton')}</span>
                  </Button>
                  <Button variant="primary" onClick={openCreateModal}>
                    <Plus size={14} strokeWidth={1.6} />
                    <span>{t('skills.createButton')}</span>
                  </Button>
                </div>
              </div>
            </Card>
          ) : (
            <Card>
              {skills.map((skill) => {
                const totalCompanions =
                  (skill.file_count ?? 0) + (skill.asset_count ?? 0);
                const hasLocalScripts =
                  skill.adaptation_hints?.includes('contains_local_scripts') ?? false;
                const isToggling = Boolean(togglingIds[skill.id]);
                const isExporting = exportingId === skill.id;

                return (
                  <CardRow key={skill.id} className="hover:bg-[var(--ink-hover)]/45 transition-colors">
                    {/* Desktop single-row & Mobile 2-row stacked layout */}
                    <div className="flex flex-col gap-2 md:flex-row md:items-center md:justify-between md:gap-3">
                      <div className="flex items-start justify-between gap-2 min-w-0 flex-1">
                        <button
                          type="button"
                          onClick={() => void openEditModal(skill)}
                          className="min-w-0 flex-1 text-left cursor-pointer fairy-focus-ring rounded-[6px] -m-1 p-1"
                        >
                          <div className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                            {skill.name}
                          </div>
                          <div className="text-[12px] truncate mt-0.5">
                            <span className="text-[var(--text-secondary)]">
                              {skill.description}
                            </span>
                            {totalCompanions > 0 && (
                              <span className="text-[var(--text-muted)] tnum">
                                {' · '}
                                {tf(t, 'skills.companionFilesCount', { count: totalCompanions })}
                              </span>
                            )}
                            {hasLocalScripts && (
                              <span className="text-[var(--text-muted)]">
                                {' · '}
                                {t('skills.localScriptsSuffix')}
                              </span>
                            )}
                          </div>
                        </button>

                        {/* Mobile top-right switch */}
                        <div className="md:hidden pt-0.5 shrink-0">
                          <Switch
                            checked={skill.is_enabled}
                            disabled={isToggling}
                            ariaLabel={tf(t, 'skills.toggleAria', { name: skill.name })}
                            onChange={(next) => void handleToggleEnabled(skill, next)}
                          />
                        </div>
                      </div>

                      {/* Desktop full action group; Mobile bottom-right action icons */}
                      <div className="flex items-center justify-end gap-1.5 shrink-0">
                        <div className="hidden md:flex items-center mr-1">
                          <Switch
                            checked={skill.is_enabled}
                            disabled={isToggling}
                            ariaLabel={tf(t, 'skills.toggleAria', { name: skill.name })}
                            onChange={(next) => void handleToggleEnabled(skill, next)}
                          />
                        </div>
                        <Button
                          variant="ghost"
                          size="icon"
                          className="h-9 w-9 md:h-8 md:w-8"
                          disabled={isExporting}
                          aria-label={tf(t, 'skills.exportAria', { name: skill.name })}
                          title={t('skills.exportZip')}
                          onClick={() => void handleExport(skill.id, skill.slug)}
                        >
                          <Download size={15} strokeWidth={1.6} />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          className="h-9 w-9 md:h-8 md:w-8"
                          aria-label={tf(t, 'skills.editAria', { name: skill.name })}
                          title={t('common.edit')}
                          onClick={() => void openEditModal(skill)}
                        >
                          <Pencil size={15} strokeWidth={1.6} />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon"
                          className="h-9 w-9 md:h-8 md:w-8 text-[var(--text-muted)] hover:text-[var(--danger)]"
                          aria-label={tf(t, 'skills.deleteAria', { name: skill.name })}
                          title={t('common.delete')}
                          onClick={() => setDeleteTarget(skill)}
                        >
                          <Trash2 size={15} strokeWidth={1.6} />
                        </Button>
                      </div>
                    </div>
                  </CardRow>
                );
              })}
            </Card>
          )}

          {/* Full-card drag overlay (only visible when dragging files over the card) */}
          {cardDragActive && (
            <div
              data-testid="skills-drop-overlay"
              className="pointer-events-none absolute inset-0 z-10 flex flex-col items-center justify-center gap-2 rounded-[12px] bg-[var(--bg-surface)]/92 border-[1.5px] border-dashed border-[var(--text-primary)] px-4 text-center"
            >
              <Upload size={22} strokeWidth={1.6} className="text-[var(--text-primary)]" />
              <div className="text-[13.5px] font-medium text-[var(--text-primary)]">
                {t('skills.dropOverlay')}
              </div>
            </div>
          )}
        </div>
      </section>

      {/* Import Skill Modal (size="md" 480px) */}
      <Modal
        open={importOpen}
        onClose={() => {
          if (!importBusy) {
            importDragDepthRef.current = 0;
            setImportDropHover(false);
            setImportOpen(false);
            setImportError(null);
            setOverwriteConflict(null);
          }
        }}
        title={t('skills.importModalTitle')}
        size="md"
        busy={importBusy}
        closeLabel={t('common.close')}
        footer={
          <>
            <div />
            <div className="flex items-center gap-2">
              <Button
                variant="secondary"
                disabled={importBusy}
                onClick={() => {
                  importDragDepthRef.current = 0;
                  setImportDropHover(false);
                  setImportOpen(false);
                }}
              >
                {t('common.cancel')}
              </Button>
              <Button
                variant="primary"
                disabled={!importFile || importBusy}
                loading={importBusy}
                onClick={() => void submitImport(false)}
              >
                {t('skills.importSubmit')}
              </Button>
            </div>
          </>
        }
      >
        <div className="space-y-4">
          <input
            ref={importFileInputRef}
            type="file"
            accept=".md,.markdown,.zip,.skill"
            className="hidden"
            data-testid="skills-import-file-input"
            onChange={handleImportInputChange}
          />

          <div
            role="button"
            tabIndex={0}
            data-testid="skills-import-dropzone"
            onClick={() => importFileInputRef.current?.click()}
            onKeyDown={(e) => {
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault();
                importFileInputRef.current?.click();
              }
            }}
            onDragEnter={(e) => {
              e.preventDefault();
              e.stopPropagation();
              importDragDepthRef.current += 1;
              setImportDropHover(true);
            }}
            onDragOver={(e) => {
              e.preventDefault();
              e.stopPropagation();
            }}
            onDragLeave={(e) => {
              e.preventDefault();
              e.stopPropagation();
              importDragDepthRef.current = Math.max(0, importDragDepthRef.current - 1);
              if (importDragDepthRef.current === 0) {
                setImportDropHover(false);
              }
            }}
            onDrop={(e) => {
              e.preventDefault();
              e.stopPropagation();
              importDragDepthRef.current = 0;
              setImportDropHover(false);
              const file = e.dataTransfer?.files?.[0] ?? null;
              handleSelectImportFile(file);
            }}
            className={[
              'rounded-[10px] border-[1.5px] border-dashed p-6 text-center transition-colors cursor-pointer fairy-focus-ring',
              importDropHover
                ? 'border-[var(--text-primary)] bg-[var(--ink-hover)]'
                : 'border-[var(--border-default)] bg-[var(--bg-well)] hover:border-[var(--text-secondary)]',
            ].join(' ')}
          >
            <Upload
              size={20}
              strokeWidth={1.6}
              className="pointer-events-none mx-auto text-[var(--text-muted)]"
            />
            <div className="pointer-events-none mt-2 text-[13.5px] font-medium text-[var(--text-primary)]">
              {t('skills.importDropTitle')}
            </div>
            <div className="pointer-events-none mt-1 text-[12px] text-[var(--text-muted)]">
              {t('skills.importDropHint')}
            </div>
          </div>

          {importFile && (
            <div className="flex items-center justify-between gap-2 px-3 py-2 rounded-[8px] bg-[var(--bg-well)] border border-[var(--border-subtle)]">
              <div className="min-w-0 flex items-center gap-2">
                <FileCode2 size={15} strokeWidth={1.6} className="shrink-0 text-[var(--text-muted)]" />
                <span className="text-[13px] font-medium text-[var(--text-primary)] truncate">
                  {importFile.name}
                </span>
                <span className="text-[12px] text-[var(--text-muted)] tnum shrink-0">
                  {formatBytes(importFile.size)}
                </span>
              </div>
              <Button
                variant="ghost"
                disabled={importBusy}
                onClick={() => importFileInputRef.current?.click()}
              >
                {t('skills.importChangeFile')}
              </Button>
            </div>
          )}

          <div className="flex items-center justify-between gap-3 py-1">
            <label
              htmlFor="skills-import-enable-switch"
              className="text-[13px] font-medium text-[var(--text-primary)] cursor-pointer"
            >
              {t('skills.importEnableImmediately')}
            </label>
            <Switch
              id="skills-import-enable-switch"
              checked={importEnabled}
              disabled={importBusy}
              ariaLabel={t('skills.importEnableImmediately')}
              onChange={setImportEnabled}
            />
          </div>

          {importError && (
            <div
              role="alert"
              className="bg-[var(--danger-soft)] text-[var(--danger)] text-[12.5px] rounded-[8px] px-3 py-2 leading-relaxed"
            >
              {importError}
            </div>
          )}
        </div>

        {/* Nested 409 skill_slug_conflict overwrite ConfirmModal */}
        <ConfirmModal
          open={overwriteConflict !== null}
          onClose={() => {
            if (!importBusy) setOverwriteConflict(null);
          }}
          title={t('skills.overwriteTitle')}
          description={tf(t, 'skills.overwriteDesc', {
            slug: overwriteConflict?.slug ?? '',
            name: overwriteConflict?.existingName || overwriteConflict?.slug || '',
          })}
          confirmLabel={t('skills.overwriteConfirm')}
          confirmVariant="danger"
          busy={importBusy}
          onConfirm={() => void submitImport(true)}
        />
      </Modal>

      {/* Create / Edit Skill Modal (size="xl" 640px) */}
      <Modal
        open={editorOpen}
        onClose={closeEditorModal}
        title={
          draft.mode === 'create'
            ? t('skills.createModalTitle')
            : t('skills.editModalTitle')
        }
        size="xl"
        busy={editorSaving}
        closeLabel={t('common.close')}
        footer={
          <>
            <div className="flex items-center gap-2.5">
              {draft.mode === 'edit' && draft.id && (
                <>
                  <Button
                    variant="secondary"
                    disabled={editorSaving || editorLoading || exportingId === draft.id}
                    onClick={() => void handleExport(draft.id!, draft.slug)}
                  >
                    <Download size={14} strokeWidth={1.6} />
                    <span>{t('skills.exportZip')}</span>
                  </Button>
                  <span className="text-[11.5px] text-[var(--text-muted)] tnum">
                    v{draft.version}
                  </span>
                </>
              )}
            </div>
            <div className="flex items-center gap-2">
              <Button
                variant="secondary"
                disabled={editorSaving}
                onClick={closeEditorModal}
              >
                {t('common.cancel')}
              </Button>
              <Button
                variant="primary"
                disabled={!canSubmitEditor}
                loading={editorSaving}
                onClick={() => void handleSaveEditor()}
              >
                {draft.mode === 'create' ? t('skills.createSubmit') : t('skills.saveButton')}
              </Button>
            </div>
          </>
        }
      >
        {editorLoading ? (
          <div className="py-12 text-center text-[13px] text-[var(--text-muted)]">
            {t('common.loading')}
          </div>
        ) : (
          <div className="space-y-4" onKeyDown={handleEditorKeyDown}>
            {rebasedFromVersion !== null && (
              <div className="bg-[var(--bg-well)] border border-[var(--border-subtle)] rounded-[8px] px-3 py-2 flex items-start gap-2 text-[12px] text-[var(--text-secondary)]">
                <Info size={14} strokeWidth={1.6} className="shrink-0 mt-0.5 text-[var(--text-muted)]" />
                <span>{tf(t, 'skills.rebasedHint', { version: rebasedFromVersion })}</span>
              </div>
            )}

            {editorError && (
              <div
                role="alert"
                className="bg-[var(--danger-soft)] text-[var(--danger)] text-[12.5px] rounded-[8px] px-3 py-2 leading-relaxed"
              >
                {editorError}
              </div>
            )}

            {/* Field 1: Name + inline optional Slug */}
            <div className="grid grid-cols-1 md:grid-cols-[2fr_1fr] gap-3">
              <div className="space-y-1.5">
                <div className="flex items-center justify-between gap-2">
                  <label
                    htmlFor="skill-name-input"
                    className="block text-[12.5px] font-medium text-[var(--text-primary)]"
                  >
                    {t('skills.fieldName')}
                  </label>
                  {nameTooLong && (
                    <span className="text-[11.5px] text-[var(--danger)] tnum">
                      {nameLen.toLocaleString()} / {MAX_NAME_LEN.toLocaleString()}
                    </span>
                  )}
                </div>
                <Input
                  id="skill-name-input"
                  value={draft.name}
                  error={nameTooLong}
                  placeholder={t('skills.fieldNamePlaceholder')}
                  onChange={(e) => setDraft((prev) => ({ ...prev, name: e.target.value }))}
                />
                {nameTooLong && (
                  <p className="text-[11.5px] text-[var(--danger)]">
                    {t('skills.err.nameTooLong')}
                  </p>
                )}
              </div>

              <div className="space-y-1.5">
                <div className="flex items-center justify-between gap-1">
                  <label
                    htmlFor="skill-slug-input"
                    className="text-[12.5px] font-medium text-[var(--text-primary)]"
                  >
                    {t('skills.fieldSlug')}
                  </label>
                  <span
                    className={[
                      'text-[11px] tnum',
                      slugInvalid ? 'text-[var(--danger)]' : 'text-[var(--text-muted)]',
                    ].join(' ')}
                  >
                    {slugLen > MAX_SLUG_LEN
                      ? `${slugLen} / ${MAX_SLUG_LEN}`
                      : t('skills.fieldSlugOptional')}
                  </span>
                </div>
                <Input
                  id="skill-slug-input"
                  mono
                  value={draft.slug}
                  error={slugInvalid}
                  placeholder={t('skills.fieldSlugPlaceholder')}
                  onChange={(e) => setDraft((prev) => ({ ...prev, slug: e.target.value }))}
                />
                {slugInvalid && (
                  <p className="text-[11.5px] text-[var(--danger)]">
                    {t('skills.err.invalidSlug')}
                  </p>
                )}
              </div>
            </div>

            {/* Field 2: Trigger Description (10..1024) */}
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <label
                  htmlFor="skill-description-input"
                  className="text-[12.5px] font-medium text-[var(--text-primary)]"
                >
                  {t('skills.fieldDescription')}
                </label>
                <span
                  className={[
                    'text-[11.5px] tnum',
                    descInvalid ? 'text-[var(--danger)]' : 'text-[var(--text-muted)]',
                  ].join(' ')}
                >
                  {descLen.toLocaleString()} / {MAX_DESC_LEN.toLocaleString()}
                </span>
              </div>
              <textarea
                id="skill-description-input"
                rows={3}
                value={draft.description}
                placeholder={t('skills.fieldDescriptionPlaceholder')}
                onChange={(e) => setDraft((prev) => ({ ...prev, description: e.target.value }))}
                className={[
                  'w-full px-3 py-2 text-[13px] leading-relaxed fairy-input resize-y',
                  descInvalid ? 'border-[var(--danger)]' : '',
                ].join(' ')}
              />
            </div>

            {/* Field 3: Instructions (Markdown, 1..60,000) */}
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <label
                  htmlFor="skill-content-input"
                  className="text-[12.5px] font-medium text-[var(--text-primary)]"
                >
                  {t('skills.fieldContent')}
                </label>
                <span
                  className={[
                    'text-[11.5px] tnum',
                    contentInvalid ? 'text-[var(--danger)]' : 'text-[var(--text-muted)]',
                  ].join(' ')}
                >
                  {contentLen.toLocaleString()} / {MAX_CONTENT_LEN.toLocaleString()}
                </span>
              </div>
              <textarea
                id="skill-content-input"
                value={draft.content}
                placeholder={t('skills.fieldContentPlaceholder')}
                onChange={(e) => setDraft((prev) => ({ ...prev, content: e.target.value }))}
                className={[
                  'w-full px-3 py-2.5 fairy-input font-mono-code text-[12.5px] leading-[1.55] min-h-[240px] md:min-h-[260px] resize-y',
                  contentInvalid ? 'border-[var(--danger)]' : '',
                ].join(' ')}
              />
            </div>

            {/* Collapsible Companion Files Section */}
            <div className="border border-[var(--border-subtle)] rounded-[10px] overflow-hidden">
              <div className="flex items-center justify-between gap-2 px-3 py-2 bg-[var(--bg-well)]/60">
                <button
                  type="button"
                  onClick={() => setCompanionExpanded((prev) => !prev)}
                  className="flex items-center gap-1.5 text-[12.5px] font-medium text-[var(--text-primary)] cursor-pointer fairy-focus-ring rounded-[5px]"
                >
                  {companionExpanded ? (
                    <ChevronDown size={14} strokeWidth={1.6} className="text-[var(--text-muted)]" />
                  ) : (
                    <ChevronRight size={14} strokeWidth={1.6} className="text-[var(--text-muted)]" />
                  )}
                  <span>{t('skills.companionSection')}</span>
                  <span className="text-[var(--text-muted)] tnum">
                    ({activeCompanionFilesCount})
                  </span>
                </button>
                <Button
                  variant="ghost"
                  className="h-7 px-2 text-[12px]"
                  onClick={() => {
                    setCompanionExpanded(true);
                    setAddingFile((prev) => !prev);
                    setNewFileError(null);
                  }}
                >
                  <Plus size={13} strokeWidth={1.6} />
                  <span>{t('skills.addCompanionFile')}</span>
                </Button>
              </div>

              {companionExpanded && (
                <div className="p-3 space-y-3 border-t border-[var(--border-subtle)]">
                  <AdaptationHintsBanner hints={draft.adaptationHints} t={t} />

                  {/* Inline Add Text File panel */}
                  {addingFile && (
                    <div className="p-3 rounded-[8px] bg-[var(--bg-well)] border border-[var(--border-subtle)] space-y-2.5">
                      <input
                        ref={localTextFileInputRef}
                        type="file"
                        accept=".md,.markdown,.txt,.json,.yaml,.yml,.csv,.tsv,.py,.sh,.js,.ts,.sql,.xml,.html,.toml,.ini"
                        className="hidden"
                        onChange={handleLoadLocalTextFile}
                      />
                      <div className="flex items-center gap-2">
                        <Input
                          mono
                          value={newFilePath}
                          placeholder={t('skills.companionPathPlaceholder')}
                          onChange={(e) => setNewFilePath(e.target.value)}
                        />
                        <Button
                          variant="secondary"
                          className="shrink-0"
                          onClick={() => localTextFileInputRef.current?.click()}
                        >
                          {t('skills.loadLocalTextFile')}
                        </Button>
                      </div>
                      <textarea
                        rows={5}
                        value={newFileContent}
                        placeholder={t('skills.companionContentPlaceholder')}
                        onChange={(e) => setNewFileContent(e.target.value)}
                        className="w-full px-3 py-2 fairy-input font-mono-code text-[12px] leading-relaxed resize-y"
                      />
                      {newFileError && (
                        <div className="text-[12px] text-[var(--danger)]">{newFileError}</div>
                      )}
                      <div className="flex items-center justify-end gap-2">
                        <Button
                          variant="secondary"
                          onClick={() => {
                            setAddingFile(false);
                            setNewFilePath('');
                            setNewFileContent('');
                            setNewFileError(null);
                          }}
                        >
                          {t('common.cancel')}
                        </Button>
                        <Button variant="primary" onClick={handleAddCompanionFile}>
                          {t('skills.companionConfirmAdd')}
                        </Button>
                      </div>
                    </div>
                  )}

                  {draft.files.length === 0 && draft.assets.length === 0 && !addingFile ? (
                    <div className="text-[12px] text-[var(--text-muted)] py-1">
                      {t('skills.companionEmpty')}
                    </div>
                  ) : (
                    <div className="space-y-2">
                      {/* Companion UTF-8 text files */}
                      {draft.files.map((file) => {
                        const fileKey = normalizePathKey(file.file_path);
                        const markedRemoved = excludedFileKeySet.has(fileKey);
                        const isExpanded = Boolean(expandedFilePaths[file.file_path]);
                        const sizeBytes = file.size_bytes ?? byteLengthUTF8(file.content);
                        const fileOversized =
                          !markedRemoved && isCompanionFileOversized(file.content);

                        return (
                          <div
                            key={file.file_path}
                            className="rounded-[8px] border border-[var(--border-subtle)] px-2.5 py-2 space-y-2"
                          >
                            <div className="flex items-center justify-between gap-2">
                              <div className="min-w-0 flex items-center gap-2">
                                <FileCode2
                                  size={14}
                                  strokeWidth={1.6}
                                  className="shrink-0 text-[var(--text-muted)]"
                                />
                                <span
                                  className={[
                                    'font-mono-code text-[12px] truncate',
                                    markedRemoved
                                      ? 'line-through text-[var(--text-muted)]'
                                      : 'text-[var(--text-primary)]',
                                  ].join(' ')}
                                >
                                  {file.file_path}
                                </span>
                                <span
                                  className={[
                                    'text-[11.5px] tnum shrink-0',
                                    fileOversized
                                      ? 'text-[var(--danger)]'
                                      : 'text-[var(--text-muted)]',
                                  ].join(' ')}
                                >
                                  {formatBytes(sizeBytes)}
                                </span>
                                {markedRemoved && (
                                  <span className="text-[11px] text-[var(--text-muted)] shrink-0">
                                    · {t('skills.companionRemoved')}
                                  </span>
                                )}
                              </div>
                              <div className="flex items-center gap-1 shrink-0">
                                {!markedRemoved && (
                                  <Button
                                    variant="ghost"
                                    className="h-7 px-2 text-[12px]"
                                    onClick={() =>
                                      setExpandedFilePaths((prev) => ({
                                        ...prev,
                                        [file.file_path]: !prev[file.file_path],
                                      }))
                                    }
                                  >
                                    {isExpanded
                                      ? t('skills.companionCollapse')
                                      : t('skills.companionViewEdit')}
                                  </Button>
                                )}
                                <Button
                                  variant="ghost"
                                  className="h-7 px-2 text-[12px] text-[var(--text-muted)] hover:text-[var(--danger)]"
                                  onClick={() => handleToggleRemoveTextFile(file.file_path)}
                                >
                                  {markedRemoved
                                    ? t('skills.companionRestore')
                                    : t('skills.companionRemove')}
                                </Button>
                              </div>
                            </div>
                            {isExpanded && !markedRemoved && (
                              <div className="space-y-1">
                                <textarea
                                  rows={6}
                                  value={file.content}
                                  onChange={(e) => {
                                    const nextVal = e.target.value;
                                    setDraft((prev) => ({
                                      ...prev,
                                      files: prev.files.map((item) =>
                                        item.file_path === file.file_path
                                          ? {
                                              ...item,
                                              content: nextVal,
                                              size_bytes: byteLengthUTF8(nextVal),
                                            }
                                          : item,
                                      ),
                                    }));
                                  }}
                                  className={[
                                    'w-full px-2.5 py-2 fairy-input font-mono-code text-[12px] leading-relaxed resize-y',
                                    fileOversized ? 'border-[var(--danger)]' : '',
                                  ].join(' ')}
                                />
                                {fileOversized && (
                                  <div className="text-[11.5px] text-[var(--danger)]">
                                    {t('skills.companionLimitError')}
                                  </div>
                                )}
                              </div>
                            )}
                          </div>
                        );
                      })}

                      {/* Binary template assets */}
                      {draft.assets.length > 0 && (
                        <div className="space-y-1.5 pt-1">
                          <div className="text-[11.5px] font-medium text-[var(--text-muted)]">
                            {t('skills.assetsLabel')}
                          </div>
                          {draft.assets.map((asset) => {
                            const markedRemoved = deletedAssetKeySet.has(
                              normalizePathKey(asset.path),
                            );
                            return (
                              <div
                                key={asset.id || asset.path}
                                className="flex items-center justify-between gap-2 rounded-[8px] border border-[var(--border-subtle)] px-2.5 py-2"
                              >
                                <div className="min-w-0 flex items-center gap-2">
                                  <FileSpreadsheet
                                    size={14}
                                    strokeWidth={1.6}
                                    className="shrink-0 text-[var(--text-muted)]"
                                  />
                                  <span
                                    className={[
                                      'font-mono-code text-[12px] truncate',
                                      markedRemoved
                                        ? 'line-through text-[var(--text-muted)]'
                                        : 'text-[var(--text-primary)]',
                                    ].join(' ')}
                                  >
                                    {asset.path}
                                  </span>
                                  <span className="text-[11.5px] text-[var(--text-muted)] tnum shrink-0">
                                    {formatBytes(asset.size_bytes)}
                                  </span>
                                  {markedRemoved && (
                                    <span className="text-[11px] text-[var(--text-muted)] shrink-0">
                                      · {t('skills.companionRemoved')}
                                    </span>
                                  )}
                                </div>
                                <Button
                                  variant="ghost"
                                  className="h-7 px-2 text-[12px] text-[var(--text-muted)] hover:text-[var(--danger)] shrink-0"
                                  onClick={() => handleToggleRemoveAsset(asset.path)}
                                >
                                  {markedRemoved
                                    ? t('skills.companionRestore')
                                    : t('skills.companionRemove')}
                                </Button>
                              </div>
                            );
                          })}
                        </div>
                      )}
                    </div>
                  )}
                </div>
              )}
            </div>
          </div>
        )}

        {/* Nested 409 Optimistic Lock ConfirmModal (1:1 SystemTab pattern) */}
        <ConfirmModal
          open={conflictVersion !== null}
          onClose={() => {
            if (!pullingLatest) setConflictVersion(null);
          }}
          title={t('skills.conflictTitle')}
          description={tf(t, 'skills.conflictDesc', { version: conflictVersion ?? draft.version })}
          confirmLabel={t('skills.conflictPullLatest')}
          confirmVariant="primary"
          leftActionLabel={tf(t, 'skills.conflictKeepLocal', {
            version: conflictVersion ?? draft.version,
          })}
          onLeftAction={() => {
            if (conflictVersion !== null) {
              setDraft((prev) => ({ ...prev, version: conflictVersion }));
              setRebasedFromVersion(conflictVersion);
            }
            setConflictVersion(null);
          }}
          busy={pullingLatest}
          onConfirm={() => void handlePullLatestSkill()}
        />
      </Modal>

      {/* Delete Confirmation Modal */}
      <ConfirmModal
        open={deleteTarget !== null}
        onClose={() => {
          if (!deleting) setDeleteTarget(null);
        }}
        title={t('skills.deleteTitle')}
        description={tf(t, 'skills.deleteDesc', { name: deleteTarget?.name ?? '' })}
        confirmLabel={t('skills.deleteConfirm')}
        confirmVariant="danger"
        busy={deleting}
        onConfirm={() => void handleConfirmDelete()}
      />
    </div>
  );
});
