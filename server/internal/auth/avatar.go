package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

var pngMagic = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

// ValidateAndDetectAvatar enforces the 2 MiB hard size cap and verifies true image magic bytes
// plus structural image headers for PNG, JPEG, and WebP. Client Content-Type and filenames are never trusted.
func ValidateAndDetectAvatar(data []byte) (contentType string, etag string, err error) {
	if len(data) == 0 {
		return "", "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请上传有效的头像图片文件")
	}
	if len(data) > protocol.MaxUserAvatarBytes {
		return "", "", httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, "头像文件大小不能超过 2 MB")
	}

	detected := http.DetectContentType(data)
	switch {
	case isValidPNG(data, detected):
		contentType = "image/png"
	case isValidJPEG(data, detected):
		contentType = "image/jpeg"
	case isValidWebP(data, detected):
		contentType = "image/webp"
	default:
		return "", "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "仅支持 PNG、JPEG 或 WebP 格式的有效图片")
	}

	sum := sha256.Sum256(data)
	etag = fmt.Sprintf(`"%x"`, sum)
	return contentType, etag, nil
}

func isValidPNG(data []byte, detected string) bool {
	if detected != "image/png" || len(data) < len(pngMagic) || !bytes.Equal(data[:len(pngMagic)], pngMagic) {
		return false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	return err == nil && cfg.Width > 0 && cfg.Height > 0
}

func isValidJPEG(data []byte, detected string) bool {
	if detected != "image/jpeg" || len(data) < 3 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
		return false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	return err == nil && cfg.Width > 0 && cfg.Height > 0
}

func isValidWebP(data []byte, detected string) bool {
	if detected != "image/webp" || len(data) < 20 {
		return false
	}
	if !bytes.Equal(data[0:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WEBP")) {
		return false
	}
	riffSize := binary.LittleEndian.Uint32(data[4:8])
	if riffSize < 12 || uint64(riffSize)+8 > uint64(len(data))+1 {
		return false
	}
	chunkTag := string(data[12:16])
	chunkSize := binary.LittleEndian.Uint32(data[16:20])
	if chunkSize == 0 || uint64(20)+uint64(chunkSize) > uint64(len(data))+1 {
		return false
	}
	switch chunkTag {
	case "VP8 ":
		// Lossy WebP keyframe header: 3-byte frame tag + 3-byte start code (0x9d 0x01 0x2a) + 4-byte dimensions.
		if len(data) < 30 || chunkSize < 10 {
			return false
		}
		if data[23] != 0x9D || data[24] != 0x01 || data[25] != 0x2A {
			return false
		}
		w := int(binary.LittleEndian.Uint16(data[26:28]) & 0x3FFF)
		h := int(binary.LittleEndian.Uint16(data[28:30]) & 0x3FFF)
		return w > 0 && h > 0
	case "VP8L":
		// Lossless WebP header: signature byte 0x2f + 4-byte packed width/height/alpha/version (version must be 0).
		if len(data) < 25 || chunkSize < 5 {
			return false
		}
		if data[20] != 0x2F {
			return false
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		return (bits >> 29) == 0
	case "VP8X":
		// Extended WebP header: 10-byte VP8X chunk payload (reserved flags must be 0).
		if len(data) < 30 || chunkSize != 10 {
			return false
		}
		return data[20]&0xC1 == 0 && data[21] == 0 && data[22] == 0 && data[23] == 0
	default:
		return false
	}
}

// readAvatarUploadBody safely enforces an HTTP transport-level MaxBytesReader before reading
// either a multipart/form-data part (field "avatar" or "file") or a raw binary request body
// to prevent large-payload OOM and return 413 cleanly on oversized uploads.
func readAvatarUploadBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请上传有效的头像图片文件")
	}
	defer r.Body.Close()

	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if mediaType, params, err := mime.ParseMediaType(ct); err == nil && mediaType == "multipart/form-data" {
		boundary := strings.TrimSpace(params["boundary"])
		if boundary == "" {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "无效的 multipart 表单请求")
		}
		// Bound total multipart request at the HTTP transport layer (2 MiB avatar + 64 KiB multipart framing).
		r.Body = http.MaxBytesReader(w, r.Body, int64(protocol.MaxUserAvatarBytes)+64*1024)
		mr := multipart.NewReader(r.Body, boundary)
		maxPartRead := int64(protocol.MaxUserAvatarBytes) + 1
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				var maxBytesErr *http.MaxBytesError
				if errors.As(err, &maxBytesErr) {
					return nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, "头像文件大小不能超过 2 MB")
				}
				return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "读取上传文件失败")
			}
			name := part.FormName()
			if name != "avatar" && name != "file" {
				_, _ = io.CopyN(io.Discard, part, 64*1024)
				_ = part.Close()
				continue
			}
			data, readErr := io.ReadAll(io.LimitReader(part, maxPartRead))
			_ = part.Close()
			if readErr != nil {
				var maxBytesErr *http.MaxBytesError
				if errors.As(readErr, &maxBytesErr) {
					return nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, "头像文件大小不能超过 2 MB")
				}
				return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "读取上传文件失败")
			}
			return data, nil
		}
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "缺少头像文件字段（请使用 avatar 或 file）")
	}

	r.Body = http.MaxBytesReader(w, r.Body, int64(protocol.MaxUserAvatarBytes))
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, "头像文件大小不能超过 2 MB")
		}
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "读取上传文件失败")
	}
	return data, nil
}

func matchETag(ifNoneMatch, etag string) bool {
	header := strings.TrimSpace(ifNoneMatch)
	if header == "" || etag == "" {
		return false
	}
	if header == "*" {
		return true
	}
	normTarget := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	for _, candidate := range strings.Split(header, ",") {
		c := strings.TrimPrefix(strings.TrimSpace(candidate), "W/")
		if c == normTarget {
			return true
		}
	}
	return false
}

// UploadAvatar validates and persists the authenticated user's personal avatar,
// appends a user_state sync event, and broadcasts UserEventUserUpdated across devices.
func (s *Service) UploadAvatar(ctx context.Context, userID string, data []byte) (protocol.UserDTO, error) {
	contentType, etag, err := ValidateAndDetectAvatar(data)
	if err != nil {
		return protocol.UserDTO{}, err
	}

	var (
		updated   store.User
		changeSeq int64
	)
	now := s.now()
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		existing, getErr := tx.GetUserByID(ctx, userID)
		if getErr != nil {
			if errors.Is(getErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "account not found")
			}
			return getErr
		}
		if existing.AvatarUpdatedAt != nil && !now.After(*existing.AvatarUpdatedAt) {
			now = existing.AvatarUpdatedAt.UTC().Add(time.Microsecond)
		}
		var upErr error
		updated, _, upErr = tx.UpsertUserAvatar(ctx, store.UserAvatar{
			UserID:      userID,
			ContentType: contentType,
			Data:        data,
			ETag:        etag,
			UpdatedAt:   now,
		})
		if upErr != nil {
			if errors.Is(upErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "account not found")
			}
			return upErr
		}
		payload, _ := json.Marshal(updated.ToDTO())
		changeSeq, upErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityUserState,
			EntityID:   userID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return upErr
	})
	if err != nil {
		return protocol.UserDTO{}, err
	}

	dto := updated.ToDTO()
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventUserUpdated,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.UserUpdatedEventData{
			User: dto,
		},
	})
	return dto, nil
}

// GetAvatar fetches the target user's avatar subject to privacy isolation:
// regular users may only read their own avatar; owner/admin may read any user's avatar.
func (s *Service) GetAvatar(ctx context.Context, requester Principal, targetUserID string) (store.UserAvatar, error) {
	targetUserID = strings.TrimSpace(targetUserID)
	if targetUserID == "" {
		return store.UserAvatar{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "尚未设置头像")
	}
	if requester.UserID != targetUserID && !requester.Role.IsAdmin() {
		return store.UserAvatar{}, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "无权访问其他用户头像")
	}
	av, err := s.store.GetUserAvatar(ctx, targetUserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.UserAvatar{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "尚未设置头像")
		}
		return store.UserAvatar{}, err
	}
	return av, nil
}

// DeleteAvatar idempotently removes the authenticated user's personal avatar,
// returning the updated UserDTO (avatar_url="") and broadcasting UserEventUserUpdated.
func (s *Service) DeleteAvatar(ctx context.Context, userID string) (protocol.UserDTO, error) {
	var (
		updated   store.User
		changeSeq int64
	)
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var delErr error
		updated, delErr = tx.DeleteUserAvatar(ctx, userID)
		if delErr != nil {
			if errors.Is(delErr, store.ErrNotFound) {
				return httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "account not found")
			}
			return delErr
		}
		payload, _ := json.Marshal(updated.ToDTO())
		changeSeq, delErr = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     userID,
			EntityType: protocol.SyncEntityUserState,
			EntityID:   userID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return delErr
	})
	if err != nil {
		return protocol.UserDTO{}, err
	}

	dto := updated.ToDTO()
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventUserUpdated,
		UserID:    userID,
		ChangeSeq: changeSeq,
		Data: protocol.UserUpdatedEventData{
			User: dto,
		},
	})
	return dto, nil
}
