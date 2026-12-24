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

// ValidateAvatarBytes performs fast client-side validation (<= 2 MiB, real PNG/JPEG/WebP header)
// before sending an avatar upload request to the server.
func ValidateAvatarBytes(data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New("请选择有效的头像图片文件")
	}
	if len(data) > protocol.MaxUserAvatarBytes {
		return "", errors.New("头像文件大小不能超过 2 MB")
	}
	detected := http.DetectContentType(data)
	switch {
	case isValidAvatarPNG(data, detected):
		return "image/png", nil
	case isValidAvatarJPEG(data, detected):
		return "image/jpeg", nil
	case isValidAvatarWebP(data, detected):
		return "image/webp", nil
	default:
		return "", errors.New("仅支持 PNG、JPEG 或 WebP 格式的有效图片")
	}
}

func isValidAvatarPNG(data []byte, detected string) bool {
	if detected != "image/png" || len(data) < len(avatarPNGMagic) || !bytes.Equal(data[:len(avatarPNGMagic)], avatarPNGMagic) {
		return false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	return err == nil && cfg.Width > 0 && cfg.Height > 0
}

func isValidAvatarJPEG(data []byte, detected string) bool {
	if detected != "image/jpeg" || len(data) < 3 || data[0] != 0xFF || data[1] != 0xD8 || data[2] != 0xFF {
		return false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	return err == nil && cfg.Width > 0 && cfg.Height > 0
}

func isValidAvatarWebP(data []byte, detected string) bool {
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
		if len(data) < 25 || chunkSize < 5 || data[20] != 0x2F {
			return false
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		return (bits >> 29) == 0
	case "VP8X":
		if len(data) < 30 || chunkSize != 10 {
			return false
		}
		return data[20]&0xC1 == 0 && data[21] == 0 && data[22] == 0 && data[23] == 0
	default:
		return false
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
// guarded by a monotonic sequence number so stale out-of-order responses never overwrite newer avatars.
func (s *AppState) SyncUserAvatar(ctx context.Context, user protocol.UserDTO) {
	key := avatarKeyForUser(user)
	if key == "" {
		s.mu.Lock()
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
	if avatarKeyForUser(user) == "" {
		s.SyncUserAvatar(context.Background(), user)
		return
	}
	// If already cached in SQLite with matching URL, hydrate instantly before confirming asynchronously.
	s.mu.RLock()
	alreadyCached := s.avatarCacheKey == avatarKeyForUser(user) && len(s.avatarCacheBytes) > 0
	bgCtx := s.bgCtx
	s.mu.RUnlock()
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
		return protocol.ChangePasswordResponse{}, errors.New("请输入当前密码")
	}
	if len(newPassword) < 8 {
		return protocol.ChangePasswordResponse{}, errors.New("新密码长度至少 8 位")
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
