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

// ValidateAndDetectAvatar enforces the 2 MiB hard size cap, pixel dimension limits (<= 4096px
// per side and <= 16M total pixels), and verifies true image magic bytes plus structural image
// headers for PNG, JPEG, and WebP. Client Content-Type and filenames are never trusted.
func ValidateAndDetectAvatar(data []byte) (contentType string, etag string, err error) {
	return ValidateAndDetectRasterImage(data, "头像")
}

// ValidateAndDetectRasterImage enforces the 2 MiB hard size cap, pixel dimension limits (<= 4096px
// per side and <= 16M total pixels), and verifies true image magic bytes plus structural image
// headers for PNG, JPEG, and WebP. SVG, GIF, HTML, and malformed images are rejected.
func ValidateAndDetectRasterImage(data []byte, entityLabel string) (contentType string, etag string, err error) {
	label := strings.TrimSpace(entityLabel)
	if label == "" {
		label = "图片"
	}
	if len(data) == 0 {
		return "", "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("请上传有效的%s图片文件", label))
	}
	if len(data) > protocol.MaxUserAvatarBytes {
		return "", "", httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, fmt.Sprintf("%s文件大小不能超过 2 MB", label))
	}

	detected := http.DetectContentType(data)
	var (
		w, h int
		ok   bool
	)
	switch {
	case detected == "image/png":
		w, h, ok = parsePNGDimensions(data)
		contentType = "image/png"
	case detected == "image/jpeg":
		w, h, ok = parseJPEGDimensions(data)
		contentType = "image/jpeg"
	case detected == "image/webp":
		w, h, ok = parseWebPDimensions(data)
		contentType = "image/webp"
	}
	if !ok {
		return "", "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "仅支持 PNG、JPEG 或 WebP 格式的有效图片")
	}
	if !isWithinAvatarDimensions(w, h) {
		return "", "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("%s图片分辨率不能超过 4096×4096", label))
	}

	sum := sha256.Sum256(data)
	etag = fmt.Sprintf(`"%x"`, sum)
	return contentType, etag, nil
}

func isWithinAvatarDimensions(w, h int) bool {
	return w > 0 && h > 0 &&
		w <= protocol.MaxUserAvatarDimension &&
		h <= protocol.MaxUserAvatarDimension &&
		int64(w)*int64(h) <= protocol.MaxUserAvatarPixels
}

func parsePNGDimensions(data []byte) (int, int, bool) {
	if len(data) < len(pngMagic) || !bytes.Equal(data[:len(pngMagic)], pngMagic) {
		return 0, 0, false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

func parseJPEGDimensions(data []byte) (int, int, bool) {
	if len(data) < 3 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
		return 0, 0, false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

func parseVP8KeyframeDims(payload []byte) (int, int, bool) {
	// Lossy WebP keyframe header: 3-byte frame tag (bit 0 == 0 for keyframe) + 3-byte start code (0x9d 0x01 0x2a) + 4-byte dimensions.
	if len(payload) < 10 {
		return 0, 0, false
	}
	if payload[0]&0x01 != 0 || payload[3] != 0x9D || payload[4] != 0x01 || payload[5] != 0x2A {
		return 0, 0, false
	}
	w := int(binary.LittleEndian.Uint16(payload[6:8]) & 0x3FFF)
	h := int(binary.LittleEndian.Uint16(payload[8:10]) & 0x3FFF)
	if w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

func parseVP8LDims(payload []byte) (int, int, bool) {
	// Lossless WebP header: signature byte 0x2f + 4-byte packed width/height/alpha/version (version must be 0).
	if len(payload) < 5 || payload[0] != 0x2F {
		return 0, 0, false
	}
	bits := binary.LittleEndian.Uint32(payload[1:5])
	if (bits >> 29) != 0 {
		return 0, 0, false
	}
	w := int(bits&0x3FFF) + 1
	h := int((bits>>14)&0x3FFF) + 1
	if w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

func parseWebPDimensions(data []byte) (int, int, bool) {
	if len(data) < 20 {
		return 0, 0, false
	}
	if !bytes.Equal(data[0:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WEBP")) {
		return 0, 0, false
	}
	riffSize := binary.LittleEndian.Uint32(data[4:8])
	if riffSize < 12 || uint64(riffSize)+8 > uint64(len(data)) {
		return 0, 0, false
	}
	end := int(riffSize) + 8
	chunkTag := string(data[12:16])
	chunkSize := binary.LittleEndian.Uint32(data[16:20])
	if chunkSize == 0 || uint64(20)+uint64(chunkSize) > uint64(end) {
		return 0, 0, false
	}
	payload := data[20 : 20+int(chunkSize)]

	switch chunkTag {
	case "VP8 ":
		return parseVP8KeyframeDims(payload)
	case "VP8L":
		return parseVP8LDims(payload)
	case "VP8X":
		// Extended WebP header: 10-byte VP8X chunk payload (reserved flags must be 0)
		// PLUS at least one subsequent valid VP8 / VP8L image bitstream chunk (rejects 30B VP8X stubs).
		if chunkSize != 10 {
			return 0, 0, false
		}
		if payload[0]&0xC1 != 0 || payload[1] != 0 || payload[2] != 0 || payload[3] != 0 {
			return 0, 0, false
		}
		canvasW := int(uint32(payload[4])|uint32(payload[5])<<8|uint32(payload[6])<<16) + 1
		canvasH := int(uint32(payload[7])|uint32(payload[8])<<8|uint32(payload[9])<<16) + 1
		if canvasW <= 0 || canvasH <= 0 {
			return 0, 0, false
		}
		offset := 20 + int(chunkSize)
		if chunkSize%2 == 1 {
			offset++
		}
		foundImageFrame := false
		for offset+8 <= end {
			tag := string(data[offset : offset+4])
			sz := binary.LittleEndian.Uint32(data[offset+4 : offset+8])
			if uint64(offset+8)+uint64(sz) > uint64(end) {
				return 0, 0, false
			}
			sub := data[offset+8 : offset+8+int(sz)]
			switch tag {
			case "VP8 ":
				fw, fh, ok := parseVP8KeyframeDims(sub)
				if !ok || !isWithinAvatarDimensions(fw, fh) {
					return 0, 0, false
				}
				foundImageFrame = true
			case "VP8L":
				fw, fh, ok := parseVP8LDims(sub)
				if !ok || !isWithinAvatarDimensions(fw, fh) {
					return 0, 0, false
				}
				foundImageFrame = true
			}
			next := offset + 8 + int(sz)
			if sz%2 == 1 {
				next++
			}
			offset = next
		}
		if !foundImageFrame {
			return 0, 0, false
		}
		return canvasW, canvasH, true
	default:
		return 0, 0, false
	}
}

// readAvatarUploadBody safely enforces an HTTP transport-level MaxBytesReader before reading
// either a multipart/form-data part (field "avatar" or "file") or a raw binary request body
// to prevent large-payload OOM and return 413 cleanly on oversized uploads.
func readAvatarUploadBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	return ReadImageUploadBody(w, r, []string{"avatar", "file"}, "头像")
}

// ReadImageUploadBody enforces an HTTP transport-level MaxBytesReader (<= 2 MiB) before reading
// either a multipart/form-data part matching fieldNames or a raw binary request body.
func ReadImageUploadBody(w http.ResponseWriter, r *http.Request, fieldNames []string, entityLabel string) ([]byte, error) {
	label := strings.TrimSpace(entityLabel)
	if label == "" {
		label = "图片"
	}
	if r.Body == nil {
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("请上传有效的%s图片文件", label))
	}
	defer r.Body.Close()

	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if mediaType, params, err := mime.ParseMediaType(ct); err == nil && mediaType == "multipart/form-data" {
		boundary := strings.TrimSpace(params["boundary"])
		if boundary == "" {
			return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "无效的 multipart 表单请求")
		}
		// Bound total multipart request at the HTTP transport layer (2 MiB image + 64 KiB multipart framing).
		r.Body = http.MaxBytesReader(w, r.Body, int64(protocol.MaxUserAvatarBytes)+64*1024)
		mr := multipart.NewReader(r.Body, boundary)
		maxPartRead := int64(protocol.MaxUserAvatarBytes) + 1
		allowedFields := make(map[string]struct{}, len(fieldNames))
		for _, f := range fieldNames {
			allowedFields[f] = struct{}{}
		}
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				var maxBytesErr *http.MaxBytesError
				if errors.As(err, &maxBytesErr) {
					return nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, fmt.Sprintf("%s文件大小不能超过 2 MB", label))
				}
				return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "读取上传文件失败")
			}
			if _, ok := allowedFields[part.FormName()]; !ok {
				_, _ = io.CopyN(io.Discard, part, 64*1024)
				_ = part.Close()
				continue
			}
			data, readErr := io.ReadAll(io.LimitReader(part, maxPartRead))
			_ = part.Close()
			if readErr != nil {
				var maxBytesErr *http.MaxBytesError
				if errors.As(readErr, &maxBytesErr) {
					return nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, fmt.Sprintf("%s文件大小不能超过 2 MB", label))
				}
				return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "读取上传文件失败")
			}
			return data, nil
		}
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, fmt.Sprintf("缺少%s文件字段（请使用 %s）", label, strings.Join(fieldNames, " 或 ")))
	}

	r.Body = http.MaxBytesReader(w, r.Body, int64(protocol.MaxUserAvatarBytes))
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, httpx.NewError(http.StatusRequestEntityTooLarge, protocol.ErrValidation, fmt.Sprintf("%s文件大小不能超过 2 MB", label))
		}
		return nil, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, "读取上传文件失败")
	}
	return data, nil
}

func matchETag(ifNoneMatch, etag string) bool {
	return MatchETag(ifNoneMatch, etag)
}

// MatchETag reports whether an HTTP If-None-Match header matches target ETag (weak or strong).
func MatchETag(ifNoneMatch, etag string) bool {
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
