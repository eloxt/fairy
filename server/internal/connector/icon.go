package connector

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

func cloneUTCTimePtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	v := t.UTC()
	return &v
}

// UploadAdminOAuthAppIcon validates a PNG/JPEG/WebP image (<= 2 MiB, <= 4096x4096, <= 16M px),
// atomically upserts oauth_connector_app_icons and advances oauth_connector_apps.icon_updated_at,
// and returns the refreshed AdminOAuthConnectorAppDTO.
func (s *Service) UploadAdminOAuthAppIcon(ctx context.Context, appID string, data []byte) (protocol.AdminOAuthConnectorAppDTO, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return protocol.AdminOAuthConnectorAppDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "连接器应用不存在")
	}
	contentType, etag, err := auth.ValidateAndDetectRasterImage(data, "应用图标")
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}

	var updated store.OAuthConnectorApp
	now := s.now().UTC()
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		existing, getErr := tx.GetOAuthConnectorAppByID(ctx, appID)
		if getErr != nil {
			if errors.Is(getErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "连接器应用不存在")
			}
			return getErr
		}
		// Ensure the millisecond cache-buster query param (?v=unix_milli) strictly advances on replace.
		if existing.IconUpdatedAt != nil && now.UnixMilli() <= existing.IconUpdatedAt.UTC().UnixMilli() {
			now = existing.IconUpdatedAt.UTC().Add(time.Millisecond)
		}
		var upErr error
		updated, _, upErr = tx.UpsertOAuthConnectorAppIcon(ctx, store.OAuthConnectorAppIcon{
			AppID:       appID,
			ContentType: contentType,
			Data:        data,
			ETag:        etag,
			UpdatedAt:   now,
		})
		if upErr != nil {
			if errors.Is(upErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "连接器应用不存在")
			}
			return upErr
		}
		return nil
	})
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}

	counts, _ := s.store.CountUserOAuthConnectionsByApp(ctx)
	return s.toAdminOAuthAppDTO(updated, counts[updated.ID]), nil
}

// DeleteAdminOAuthAppIcon idempotently removes the uploaded icon for an OAuth connector app
// and clears icon_updated_at in a single transaction.
func (s *Service) DeleteAdminOAuthAppIcon(ctx context.Context, appID string) (protocol.AdminOAuthConnectorAppDTO, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return protocol.AdminOAuthConnectorAppDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "连接器应用不存在")
	}

	var updated store.OAuthConnectorApp
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var delErr error
		updated, delErr = tx.DeleteOAuthConnectorAppIcon(ctx, appID)
		if delErr != nil {
			if errors.Is(delErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "连接器应用不存在")
			}
			return delErr
		}
		return nil
	})
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}

	counts, _ := s.store.CountUserOAuthConnectionsByApp(ctx)
	return s.toAdminOAuthAppDTO(updated, counts[updated.ID]), nil
}

// GetOAuthAppIcon fetches the uploaded icon bytes and metadata for any active logged-in user.
func (s *Service) GetOAuthAppIcon(ctx context.Context, appID string) (store.OAuthConnectorAppIcon, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return store.OAuthConnectorAppIcon{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "连接器图标不存在")
	}
	icon, err := s.store.GetOAuthConnectorAppIcon(ctx, appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.OAuthConnectorAppIcon{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "连接器图标不存在")
		}
		return store.OAuthConnectorAppIcon{}, err
	}
	return icon, nil
}
