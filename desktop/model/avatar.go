package model

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"

	"github.com/eloxt/fairy/shared/protocol"
)

// UserAvatarSnapshot holds the current authenticated user's avatar image bytes along with a
// monotonic version number so UI memos decode bitmaps only when the avatar actually changes.
type UserAvatarSnapshot struct {
	Key     string
	Data    []byte
	ETag    string
	Version uint64
}

func userAvatarSnapshotEqual(a, b UserAvatarSnapshot) bool {
	return a.Version == b.Version && a.Key == b.Key && len(a.Data) == len(b.Data)
}

var avatarPNGMagic = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

// ValidateAvatarBytes performs fast client-side validation (<= 2 MiB, <= 4096px per side,
// <= 16M total pixels, real PNG/JPEG/WebP header & frame structure) before uploading to the server.
func ValidateAvatarBytes(data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New(T("avatar.select_valid_image"))
	}
	if len(data) > protocol.MaxUserAvatarBytes {
		return "", errors.New(T("avatar.too_large"))
	}
	detected := http.DetectContentType(data)
	var (
		w, h        int
		ok          bool
		contentType string
	)
	switch detected {
	case "image/png":
		w, h, ok = parsePNGDimensions(data)
		contentType = "image/png"
	case "image/jpeg":
		w, h, ok = parseJPEGDimensions(data)
		contentType = "image/jpeg"
	case "image/webp":
		w, h, ok = parseWebPDimensions(data)
		contentType = "image/webp"
	}
	if !ok {
		return "", errors.New(T("avatar.invalid_format"))
	}
	if !isWithinAvatarDimensions(w, h) {
		return "", errors.New(T("avatar.too_wide"))
	}
	return contentType, nil
}

func isWithinAvatarDimensions(w, h int) bool {
	return w > 0 && h > 0 &&
		w <= protocol.MaxUserAvatarDimension &&
		h <= protocol.MaxUserAvatarDimension &&
		int64(w)*int64(h) <= protocol.MaxUserAvatarPixels
}

func parsePNGDimensions(data []byte) (int, int, bool) {
	if len(data) < len(avatarPNGMagic) || !bytes.Equal(data[:len(avatarPNGMagic)], avatarPNGMagic) {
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

func avatarKeyForUser(u protocol.UserDTO) string {
	url := strings.TrimSpace(u.AvatarURL)
	if u.ID == "" || url == "" {
		return ""
	}
	return u.ID + "|" + url
}

// clearAvatarCacheLocked bumps avatarSeq and clears in-memory avatar bytes. Caller must hold s.mu.
func (s *AppState) clearAvatarCacheLocked() uint64 {
	s.avatarSeq++
	s.avatarCacheKey = ""
	s.avatarCacheETag = ""
	s.avatarCacheBytes = nil
	return s.avatarSeq
}

// setAvatarCacheLocked stores validated avatar bytes under a new monotonic sequence. Caller must hold s.mu.
func (s *AppState) setAvatarCacheLocked(key, etag string, data []byte) (UserAvatarSnapshot, uint64) {
	s.avatarSeq++
	cp := append([]byte(nil), data...)
	s.avatarCacheKey = key
	s.avatarCacheETag = etag
	s.avatarCacheBytes = cp
	snap := UserAvatarSnapshot{
		Key:     key,
		Data:    cp,
		ETag:    etag,
		Version: s.avatarSeq,
	}
	return snap, s.avatarSeq
}

// hydrateUserAvatarFromStore loads cached avatar bytes from SQLite without blocking on network.
func (s *AppState) hydrateUserAvatarFromStore(user protocol.UserDTO) {
	key := avatarKeyForUser(user)
	if key == "" || s.Store == nil {
		s.mu.Lock()
		seq := s.clearAvatarCacheLocked()
		s.mu.Unlock()
		s.dispatch(func() {
			s.UserAvatar.Set(UserAvatarSnapshot{Version: seq})
		})
		return
	}
	cachedURL, etag, data, err := s.Store.LoadUserAvatar(user.ID)
	if err != nil || len(data) == 0 || strings.TrimSpace(cachedURL) != strings.TrimSpace(user.AvatarURL) {
		return
	}
	s.mu.Lock()
	snap, _ := s.setAvatarCacheLocked(key, etag, data)
	s.mu.Unlock()
	s.dispatch(func() {
		s.UserAvatar.Set(snap)
	})
}

// SyncUserAvatar synchronizes the current user's avatar bytes from the server (or clears them when removed),
// guarded by a monotonic sequence number and active-user ownership check so stale or cross-account updates
// never overwrite or wipe the active account's avatar.
func (s *AppState) SyncUserAvatar(ctx context.Context, user protocol.UserDTO) {
	key := avatarKeyForUser(user)
	if key == "" {
		s.mu.Lock()
		if s.cachedUserID != "" && user.ID != "" && s.cachedUserID != user.ID {
			s.mu.Unlock()
			return
		}
		seq := s.clearAvatarCacheLocked()
		s.mu.Unlock()
		if s.Store != nil && user.ID != "" {
			_ = s.Store.DeleteUserAvatar(user.ID)
		}
		s.dispatch(func() {
			s.UserAvatar.Set(UserAvatarSnapshot{Version: seq})
		})
		return
	}

	s.mu.Lock()
	if s.cachedUserID != "" && user.ID != "" && s.cachedUserID != user.ID {
		s.mu.Unlock()
		return
	}
	if s.avatarCacheKey == key && len(s.avatarCacheBytes) > 0 {
		s.mu.Unlock()
		return
	}
	ifNoneMatch := ""
	if strings.HasPrefix(s.avatarCacheKey, user.ID+"|") {
		ifNoneMatch = s.avatarCacheETag
	}
	startUserID := s.cachedUserID
	s.avatarSeq++
	reqSeq := s.avatarSeq
	s.mu.Unlock()

	if ctx == nil {
		ctx = s.bgCtx
	}
	if ctx == nil {
		ctx = context.Background()
	}

	data, _, etag, notModified, err := s.Client.GetMyAvatar(ctx, ifNoneMatch)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			s.mu.Lock()
			if s.avatarSeq != reqSeq {
				s.mu.Unlock()
				return
			}
			seq := s.clearAvatarCacheLocked()
			s.mu.Unlock()
			if s.Store != nil && user.ID != "" {
				_ = s.Store.DeleteUserAvatar(user.ID)
			}
			s.dispatch(func() {
				s.UserAvatar.Set(UserAvatarSnapshot{Version: seq})
			})
		}
		return
	}

	if notModified {
		s.mu.Lock()
		if s.avatarSeq != reqSeq || len(s.avatarCacheBytes) == 0 || (startUserID != "" && s.cachedUserID != startUserID) {
			s.mu.Unlock()
			return
		}
		s.avatarCacheKey = key
		if etag != "" {
			s.avatarCacheETag = etag
		}
		snap := UserAvatarSnapshot{
			Key:     key,
			Data:    append([]byte(nil), s.avatarCacheBytes...),
			ETag:    s.avatarCacheETag,
			Version: s.avatarSeq,
		}
		s.mu.Unlock()
		if s.Store != nil && user.ID != "" {
			_ = s.Store.SaveUserAvatar(user.ID, user.AvatarURL, snap.ETag, snap.Data)
		}
		s.dispatch(func() {
			s.UserAvatar.Set(snap)
		})
		return
	}

	if len(data) == 0 {
		return
	}
	cp := append([]byte(nil), data...)
	s.mu.Lock()
	if s.avatarSeq != reqSeq || (startUserID != "" && s.cachedUserID != startUserID) {
		s.mu.Unlock()
		return
	}
	s.avatarCacheKey = key
	s.avatarCacheETag = etag
	s.avatarCacheBytes = cp
	snap := UserAvatarSnapshot{
		Key:     key,
		Data:    cp,
		ETag:    etag,
		Version: reqSeq,
	}
	s.mu.Unlock()

	if s.Store != nil && user.ID != "" {
		_ = s.Store.SaveUserAvatar(user.ID, user.AvatarURL, etag, cp)
	}
	s.dispatch(func() {
		s.UserAvatar.Set(snap)
	})
}

func (s *AppState) syncUserAvatarAsync(user protocol.UserDTO) {
	s.mu.RLock()
	mismatch := s.cachedUserID != "" && user.ID != "" && s.cachedUserID != user.ID
	bgCtx := s.bgCtx
	alreadyCached := s.avatarCacheKey == avatarKeyForUser(user) && len(s.avatarCacheBytes) > 0
	s.mu.RUnlock()
	if mismatch {
		return
	}
	if avatarKeyForUser(user) == "" {
		s.SyncUserAvatar(context.Background(), user)
		return
	}
	if alreadyCached {
		return
	}
	go s.SyncUserAvatar(bgCtx, user)
}

// UploadMyAvatar validates, uploads, and immediately updates CurrentUser + UserAvatar caches & signals.
func (s *AppState) UploadMyAvatar(ctx context.Context, data []byte) (protocol.UserDTO, error) {
	if _, err := ValidateAvatarBytes(data); err != nil {
		return protocol.UserDTO{}, err
	}
	s.mu.RLock()
	startUserID := s.cachedUserID
	s.mu.RUnlock()

	dto, err := s.Client.UploadMyAvatar(ctx, data)
	if err != nil {
		return protocol.UserDTO{}, err
	}
	key := avatarKeyForUser(dto)
	cp := append([]byte(nil), data...)
	s.mu.Lock()
	if startUserID != "" && s.cachedUserID != startUserID {
		s.mu.Unlock()
		return dto, nil
	}
	snap, _ := s.setAvatarCacheLocked(key, "", cp)
	s.mu.Unlock()

	if s.Store != nil && dto.ID != "" {
		_ = s.Store.SaveUser(dto)
		_ = s.Store.SaveUserAvatar(dto.ID, dto.AvatarURL, "", cp)
	}
	s.dispatch(func() {
		u := dto
		s.CurrentUser.Set(&u)
		s.UserAvatar.Set(snap)
	})
	return dto, nil
}

// DeleteMyAvatar removes the authenticated user's custom avatar and immediately reverts to placeholder.
func (s *AppState) DeleteMyAvatar(ctx context.Context) (protocol.UserDTO, error) {
	s.mu.RLock()
	startUserID := s.cachedUserID
	s.mu.RUnlock()

	dto, err := s.Client.DeleteMyAvatar(ctx)
	if err != nil {
		return protocol.UserDTO{}, err
	}
	s.mu.Lock()
	if startUserID != "" && s.cachedUserID != startUserID {
		s.mu.Unlock()
		return dto, nil
	}
	seq := s.clearAvatarCacheLocked()
	s.mu.Unlock()

	if s.Store != nil && dto.ID != "" {
		_ = s.Store.SaveUser(dto)
		_ = s.Store.DeleteUserAvatar(dto.ID)
	}
	s.dispatch(func() {
		u := dto
		s.CurrentUser.Set(&u)
		s.UserAvatar.Set(UserAvatarSnapshot{Version: seq})
	})
	return dto, nil
}

// ChangePassword invokes POST /v1/auth/change-password, revoking other devices while keeping the current session.
func (s *AppState) ChangePassword(ctx context.Context, currentPassword, newPassword string) (protocol.ChangePasswordResponse, error) {
	if strings.TrimSpace(currentPassword) == "" {
		return protocol.ChangePasswordResponse{}, errors.New(T("auth.current_password_empty"))
	}
	if len(newPassword) < 8 {
		return protocol.ChangePasswordResponse{}, errors.New(T("auth.new_password_too_short"))
	}
	if len(newPassword) > 128 {
		return protocol.ChangePasswordResponse{}, errors.New(T("auth.new_password_too_long"))
	}
	return s.Client.ChangePassword(ctx, protocol.ChangePasswordRequest{
		CurrentPassword: currentPassword,
		NewPassword:     newPassword,
	})
}

// pickInitialSelectedBotID selects the protected default Fairy bot when available,
// falling back to the first bot in the sorted slice.
func pickInitialSelectedBotID(bots []protocol.BotDTO) string {
	for _, b := range bots {
		if b.IsDefault {
			return b.ID
		}
	}
	if len(bots) > 0 {
		return bots[0].ID
	}
	return ""
}
