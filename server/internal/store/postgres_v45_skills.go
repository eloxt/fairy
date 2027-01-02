package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/eloxt/fairy/shared/protocol"
)

const skillSelectCols = `id::text, scope, owner_user_id::text, bot_id::text, slug, name, description, content, frontmatter_meta, files_json, is_enabled, sort_order, version, created_by, created_at, updated_at`
const skillAssetSelectColsMeta = `id::text, skill_id::text, path, filename, mime_type, size_bytes, sha256, NULL::bytea, created_at`
const skillAssetSelectColsFull = `id::text, skill_id::text, path, filename, mime_type, size_bytes, sha256, data, created_at`

func scanSkill(row pgx.Row) (Skill, error) {
	var (
		sk        Skill
		scope     string
		createdBy string
		metaRaw   []byte
		filesRaw  []byte
	)
	err := row.Scan(
		&sk.ID, &scope, &sk.OwnerUserID, &sk.BotID,
		&sk.Slug, &sk.Name, &sk.Description, &sk.Content,
		&metaRaw, &filesRaw,
		&sk.IsEnabled, &sk.SortOrder, &sk.Version, &createdBy,
		&sk.CreatedAt, &sk.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Skill{}, ErrNotFound
	}
	if err != nil {
		return Skill{}, err
	}
	sk.Scope = protocol.SkillScope(scope)
	sk.CreatedBy = protocol.SkillCreatedBy(createdBy)
	if len(metaRaw) > 0 && string(metaRaw) != "null" {
		_ = json.Unmarshal(metaRaw, &sk.FrontmatterMeta)
	}
	if len(filesRaw) > 0 && string(filesRaw) != "null" {
		_ = json.Unmarshal(filesRaw, &sk.Files)
	}
	return sk, nil
}

func scanSkillAsset(row pgx.Row) (SkillAsset, error) {
	var a SkillAsset
	err := row.Scan(
		&a.ID, &a.SkillID, &a.Path, &a.Filename, &a.MIMEType,
		&a.SizeBytes, &a.SHA256, &a.Data, &a.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return SkillAsset{}, ErrNotFound
	}
	if err != nil {
		return SkillAsset{}, err
	}
	return a, nil
}

func isPGUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func marshalSkillJSON(meta protocol.SkillFrontmatterMeta, files []SkillFile) ([]byte, []byte, error) {
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return nil, nil, err
	}
	if len(metaJSON) == 0 || string(metaJSON) == "null" {
		metaJSON = []byte("{}")
	}
	if len(files) == 0 {
		return metaJSON, []byte("[]"), nil
	}
	filesJSON, err := json.Marshal(files)
	if err != nil {
		return nil, nil, err
	}
	return metaJSON, filesJSON, nil
}

func (s *PostgresStore) CreateSkill(ctx context.Context, sk Skill, assets []SkillAsset) (Skill, []SkillAsset, error) {
	if strings.TrimSpace(sk.ID) == "" {
		sk.ID = uuid.NewString()
	} else if !isValidUUIDString(sk.ID) {
		return Skill{}, nil, ErrNotFound
	}
	if !sk.Scope.IsValid() {
		return Skill{}, nil, ErrConflict
	}
	var ownerPtr, botPtr *string
	if sk.Scope == protocol.SkillScopeBot {
		if sk.OwnerUserID == nil || sk.BotID == nil || !isValidUUIDString(*sk.OwnerUserID) || !isValidUUIDString(*sk.BotID) {
			return Skill{}, nil, ErrNotFound
		}
		o := strings.TrimSpace(*sk.OwnerUserID)
		b := strings.TrimSpace(*sk.BotID)
		ownerPtr = &o
		botPtr = &b
	}
	if !sk.CreatedBy.IsValid() {
		sk.CreatedBy = protocol.SkillCreatedByUI
	}
	metaJSON, filesJSON, err := marshalSkillJSON(sk.FrontmatterMeta, sk.Files)
	if err != nil {
		return Skill{}, nil, err
	}

	var (
		created      Skill
		createdAsset []SkillAsset
	)
	err = s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		var qErr error
		created, qErr = scanSkill(ptx.db.QueryRow(ctx, `
			INSERT INTO skills (
				id, scope, owner_user_id, bot_id, slug, name, description, content,
				frontmatter_meta, files_json, is_enabled, sort_order, version, created_by
			)
			VALUES (
				$1::uuid, $2, $3::uuid, $4::uuid, $5, $6, $7, $8,
				$9::jsonb, $10::jsonb, $11, $12, 1, $13
			)
			RETURNING `+skillSelectCols,
			sk.ID, string(sk.Scope), ownerPtr, botPtr, sk.Slug, sk.Name, sk.Description, sk.Content,
			string(metaJSON), string(filesJSON), sk.IsEnabled, sk.SortOrder, string(sk.CreatedBy),
		))
		if qErr != nil {
			if isPGUniqueViolation(qErr) {
				return ErrConflict
			}
			return qErr
		}

		for _, a := range assets {
			if strings.TrimSpace(a.ID) == "" {
				a.ID = uuid.NewString()
			}
			if a.SizeBytes <= 0 {
				a.SizeBytes = len(a.Data)
			}
			if _, aErr := ptx.db.Exec(ctx, `
				INSERT INTO skill_assets (id, skill_id, path, filename, mime_type, size_bytes, sha256, data)
				VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8)
				ON CONFLICT (skill_id, path) DO UPDATE
				SET filename = EXCLUDED.filename,
				    mime_type = EXCLUDED.mime_type,
				    size_bytes = EXCLUDED.size_bytes,
				    sha256 = EXCLUDED.sha256,
				    data = EXCLUDED.data`,
				a.ID, created.ID, a.Path, a.Filename, a.MIMEType, a.SizeBytes, a.SHA256, a.Data,
			); aErr != nil {
				return aErr
			}
		}

		createdAsset, qErr = ptx.ListSkillAssets(ctx, created.ID, false)
		return qErr
	})
	if err != nil {
		return Skill{}, nil, err
	}
	return created, createdAsset, nil
}

func (s *PostgresStore) GetSkillByID(ctx context.Context, id string) (Skill, []SkillAsset, error) {
	if !isValidUUIDString(id) {
		return Skill{}, nil, ErrNotFound
	}
	sk, err := scanSkill(s.db.QueryRow(ctx, `
		SELECT `+skillSelectCols+`
		FROM skills
		WHERE id = $1::uuid`,
		strings.TrimSpace(id),
	))
	if err != nil {
		return Skill{}, nil, err
	}
	assets, err := s.ListSkillAssets(ctx, sk.ID, false)
	if err != nil {
		return Skill{}, nil, err
	}
	return sk, assets, nil
}

func (s *PostgresStore) GetSkillBySlug(ctx context.Context, scope protocol.SkillScope, ownerUserID, botID, slug string) (Skill, []SkillAsset, error) {
	slug = strings.TrimSpace(slug)
	if slug == "" || !scope.IsValid() {
		return Skill{}, nil, ErrNotFound
	}
	var row pgx.Row
	if scope == protocol.SkillScopeGlobal {
		row = s.db.QueryRow(ctx, `
			SELECT `+skillSelectCols+`
			FROM skills
			WHERE scope = 'global' AND slug = $1`,
			slug,
		)
	} else {
		if !isValidUUIDString(ownerUserID) || !isValidUUIDString(botID) {
			return Skill{}, nil, ErrNotFound
		}
		row = s.db.QueryRow(ctx, `
			SELECT `+skillSelectCols+`
			FROM skills
			WHERE scope = 'bot' AND owner_user_id = $1::uuid AND bot_id = $2::uuid AND slug = $3`,
			strings.TrimSpace(ownerUserID), strings.TrimSpace(botID), slug,
		)
	}
	sk, err := scanSkill(row)
	if err != nil {
		return Skill{}, nil, err
	}
	assets, err := s.ListSkillAssets(ctx, sk.ID, false)
	if err != nil {
		return Skill{}, nil, err
	}
	return sk, assets, nil
}

func (s *PostgresStore) ListGlobalSkills(ctx context.Context, enabledOnly bool) ([]Skill, map[string]int, error) {
	query := `
		SELECT ` + skillSelectCols + `
		FROM skills
		WHERE scope = 'global'`
	if enabledOnly {
		query += ` AND is_enabled = TRUE`
	}
	query += ` ORDER BY sort_order ASC, slug ASC`

	rows, err := s.db.Query(ctx, query)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	out := make([]Skill, 0)
	ids := make([]string, 0)
	for rows.Next() {
		sk, sErr := scanSkill(rows)
		if sErr != nil {
			return nil, nil, sErr
		}
		out = append(out, sk)
		ids = append(ids, sk.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	counts, err := s.countSkillAssetsBySkillIDs(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	return out, counts, nil
}

func (s *PostgresStore) ListBotSkills(ctx context.Context, ownerUserID, botID string, enabledOnly bool) ([]Skill, map[string]int, error) {
	if !isValidUUIDString(ownerUserID) || !isValidUUIDString(botID) {
		return []Skill{}, map[string]int{}, nil
	}
	query := `
		SELECT ` + skillSelectCols + `
		FROM skills
		WHERE scope = 'bot' AND owner_user_id = $1::uuid AND bot_id = $2::uuid`
	if enabledOnly {
		query += ` AND is_enabled = TRUE`
	}
	query += ` ORDER BY sort_order ASC, slug ASC`

	rows, err := s.db.Query(ctx, query, strings.TrimSpace(ownerUserID), strings.TrimSpace(botID))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	out := make([]Skill, 0)
	ids := make([]string, 0)
	for rows.Next() {
		sk, sErr := scanSkill(rows)
		if sErr != nil {
			return nil, nil, sErr
		}
		out = append(out, sk)
		ids = append(ids, sk.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	counts, err := s.countSkillAssetsBySkillIDs(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	return out, counts, nil
}

func (s *PostgresStore) countSkillAssetsBySkillIDs(ctx context.Context, skillIDs []string) (map[string]int, error) {
	counts := make(map[string]int, len(skillIDs))
	if len(skillIDs) == 0 {
		return counts, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT skill_id::text, COUNT(*)
		FROM skill_assets
		WHERE skill_id = ANY($1::uuid[])
		GROUP BY skill_id`,
		skillIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var cnt int
		if err := rows.Scan(&id, &cnt); err != nil {
			return nil, err
		}
		counts[id] = cnt
	}
	return counts, rows.Err()
}

func (s *PostgresStore) UpdateSkill(
	ctx context.Context,
	sk Skill,
	expectedVersion *int,
	replaceAssets bool,
	newAssets []SkillAsset,
	deleteAssetPaths []string,
) (Skill, []SkillAsset, error) {
	if !isValidUUIDString(sk.ID) {
		return Skill{}, nil, ErrNotFound
	}
	metaJSON, filesJSON, err := marshalSkillJSON(sk.FrontmatterMeta, sk.Files)
	if err != nil {
		return Skill{}, nil, err
	}

	var (
		updated       Skill
		updatedAssets []SkillAsset
	)
	err = s.InTx(ctx, func(ctx context.Context, tx Store) error {
		ptx := tx.(*PostgresStore)
		var row pgx.Row
		if expectedVersion != nil {
			row = ptx.db.QueryRow(ctx, `
				UPDATE skills
				SET slug = $2,
				    name = $3,
				    description = $4,
				    content = $5,
				    frontmatter_meta = $6::jsonb,
				    files_json = $7::jsonb,
				    is_enabled = $8,
				    sort_order = $9,
				    version = version + 1,
				    updated_at = now()
				WHERE id = $1::uuid AND version = $10
				RETURNING `+skillSelectCols,
				sk.ID, sk.Slug, sk.Name, sk.Description, sk.Content,
				string(metaJSON), string(filesJSON), sk.IsEnabled, sk.SortOrder, *expectedVersion,
			)
		} else {
			row = ptx.db.QueryRow(ctx, `
				UPDATE skills
				SET slug = $2,
				    name = $3,
				    description = $4,
				    content = $5,
				    frontmatter_meta = $6::jsonb,
				    files_json = $7::jsonb,
				    is_enabled = $8,
				    sort_order = $9,
				    version = version + 1,
				    updated_at = now()
				WHERE id = $1::uuid
				RETURNING `+skillSelectCols,
				sk.ID, sk.Slug, sk.Name, sk.Description, sk.Content,
				string(metaJSON), string(filesJSON), sk.IsEnabled, sk.SortOrder,
			)
		}
		var uErr error
		updated, uErr = scanSkill(row)
		if uErr != nil {
			if isPGUniqueViolation(uErr) {
				return ErrConflict
			}
			if errors.Is(uErr, ErrNotFound) && expectedVersion != nil {
				// Distinguish missing skill vs optimistic lock mismatch.
				var exists bool
				if cErr := ptx.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM skills WHERE id = $1::uuid)`, sk.ID).Scan(&exists); cErr == nil && exists {
					return ErrConflict
				}
			}
			return uErr
		}

		if replaceAssets {
			if _, dErr := ptx.db.Exec(ctx, `DELETE FROM skill_assets WHERE skill_id = $1::uuid`, updated.ID); dErr != nil {
				return dErr
			}
		} else if len(deleteAssetPaths) > 0 {
			if _, dErr := ptx.db.Exec(ctx, `DELETE FROM skill_assets WHERE skill_id = $1::uuid AND path = ANY($2::text[])`, updated.ID, deleteAssetPaths); dErr != nil {
				return dErr
			}
		}

		for _, a := range newAssets {
			if strings.TrimSpace(a.ID) == "" {
				a.ID = uuid.NewString()
			}
			if a.SizeBytes <= 0 {
				a.SizeBytes = len(a.Data)
			}
			if _, aErr := ptx.db.Exec(ctx, `
				INSERT INTO skill_assets (id, skill_id, path, filename, mime_type, size_bytes, sha256, data)
				VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8)
				ON CONFLICT (skill_id, path) DO UPDATE
				SET filename = EXCLUDED.filename,
				    mime_type = EXCLUDED.mime_type,
				    size_bytes = EXCLUDED.size_bytes,
				    sha256 = EXCLUDED.sha256,
				    data = EXCLUDED.data`,
				a.ID, updated.ID, a.Path, a.Filename, a.MIMEType, a.SizeBytes, a.SHA256, a.Data,
			); aErr != nil {
				return aErr
			}
		}

		updatedAssets, uErr = ptx.ListSkillAssets(ctx, updated.ID, false)
		return uErr
	})
	if err != nil {
		return Skill{}, nil, err
	}
	return updated, updatedAssets, nil
}

func (s *PostgresStore) DeleteSkill(ctx context.Context, id string, expectedVersion *int) (Skill, error) {
	if !isValidUUIDString(id) {
		return Skill{}, ErrNotFound
	}
	id = strings.TrimSpace(id)
	var row pgx.Row
	if expectedVersion != nil {
		row = s.db.QueryRow(ctx, `
			DELETE FROM skills
			WHERE id = $1::uuid AND version = $2
			RETURNING `+skillSelectCols,
			id, *expectedVersion,
		)
	} else {
		row = s.db.QueryRow(ctx, `
			DELETE FROM skills
			WHERE id = $1::uuid
			RETURNING `+skillSelectCols,
			id,
		)
	}
	deleted, err := scanSkill(row)
	if err != nil {
		if errors.Is(err, ErrNotFound) && expectedVersion != nil {
			var exists bool
			if cErr := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM skills WHERE id = $1::uuid)`, id).Scan(&exists); cErr == nil && exists {
				return Skill{}, ErrConflict
			}
		}
		return Skill{}, err
	}
	return deleted, nil
}

func (s *PostgresStore) GetSkillAssetByPath(ctx context.Context, skillID, assetPath string) (SkillAsset, error) {
	if !isValidUUIDString(skillID) {
		return SkillAsset{}, ErrNotFound
	}
	return scanSkillAsset(s.db.QueryRow(ctx, `
		SELECT `+skillAssetSelectColsFull+`
		FROM skill_assets
		WHERE skill_id = $1::uuid AND path = $2`,
		strings.TrimSpace(skillID), strings.TrimSpace(assetPath),
	))
}

func (s *PostgresStore) ListSkillAssets(ctx context.Context, skillID string, includeData bool) ([]SkillAsset, error) {
	if !isValidUUIDString(skillID) {
		return []SkillAsset{}, nil
	}
	cols := skillAssetSelectColsMeta
	if includeData {
		cols = skillAssetSelectColsFull
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+cols+`
		FROM skill_assets
		WHERE skill_id = $1::uuid
		ORDER BY path ASC`,
		strings.TrimSpace(skillID),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SkillAsset, 0)
	for rows.Next() {
		a, sErr := scanSkillAsset(rows)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PostgresStore) FindAttachedByBotSHA256(ctx context.Context, userID, botID, sha256Hex string) (Attachment, error) {
	if !isValidUUIDString(userID) || !isValidUUIDString(botID) {
		return Attachment{}, ErrNotFound
	}
	sha256Hex = strings.ToLower(strings.TrimSpace(sha256Hex))
	if sha256Hex == "" {
		return Attachment{}, ErrNotFound
	}
	return scanAttachment(s.db.QueryRow(ctx, `
		SELECT `+attachmentSelectColsLite+`
		FROM attachments
		WHERE user_id = $1::uuid AND bot_id = $2::uuid AND status = 'attached' AND lower(sha256) = $3
		ORDER BY created_at DESC
		LIMIT 1`,
		strings.TrimSpace(userID), strings.TrimSpace(botID), sha256Hex,
	))
}

var _ = time.UTC
