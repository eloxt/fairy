package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/eloxt/fairy/shared/protocol"
)

// ValidateConnectorIconBytes validates an OAuth connector app icon image before uploading:
// <= 2 MiB, <= 4096px per side, <= 16M total pixels, and real PNG/JPEG/WebP frame headers
// (explicitly rejecting SVG, spoofed extensions, and malformed files).
func ValidateConnectorIconBytes(data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New(T("conn_icon.select_valid"))
	}
	if len(data) > protocol.MaxConnectorIconBytes {
		return "", errors.New(T("conn_icon.too_large"))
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
		return "", errors.New(T("conn_icon.invalid_format"))
	}
	if !isWithinConnectorIconDimensions(w, h) {
		return "", errors.New(T("conn_icon.too_wide"))
	}
	return contentType, nil
}

func isWithinConnectorIconDimensions(w, h int) bool {
	return w > 0 && h > 0 &&
		w <= protocol.MaxConnectorIconDimension &&
		h <= protocol.MaxConnectorIconDimension &&
		int64(w)*int64(h) <= protocol.MaxConnectorIconPixels
}

// --- Client HTTP Methods for OAuth Connector Icons ---

func (c *Client) UploadAdminOAuthAppIcon(ctx context.Context, appID, contentType string, data []byte) (protocol.AdminOAuthConnectorAppDTO, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return protocol.AdminOAuthConnectorAppDTO{}, errors.New("invalid oauth app id")
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = http.DetectContentType(data)
	}
	endpoint := c.BaseURL() + "/v1/admin/oauth-apps/" + url.PathEscape(appID) + "/icon"
	var reqTokenGen uint64
	attempt := func(forceRefresh bool) (*http.Response, []byte, error) {
		var tok string
		var err error
		if forceRefresh {
			res, rErr := c.Refresh(ctx)
			if rErr != nil {
				return nil, nil, rErr
			}
			tok = res.AccessToken
		} else {
			tok, err = c.getAccessToken(ctx)
			if err != nil {
				return nil, nil, err
			}
		}
		reqTokenGen = c.currentTokenGen()
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(data))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Content-Type", contentType)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		c.applyAcceptLanguage(req)
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp, raw, err
	}

	resp, raw, err := attempt(false)
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.HasRefreshToken() {
		resp2, raw2, err2 := attempt(true)
		if err2 != nil {
			return protocol.AdminOAuthConnectorAppDTO{}, err2
		}
		resp, raw = resp2, raw2
	}
	if resp.StatusCode >= 400 {
		apiErr := parseAPIError(resp.StatusCode, raw)
		if apiErr.Code == protocol.ErrAccountDisabled || apiErr.Code == protocol.ErrAccountRejected {
			c.notifyRevokedForGen(reqTokenGen, "", apiErr.Code, apiErr.Message)
		} else if resp.StatusCode == http.StatusUnauthorized {
			c.notifyRevokedForGen(reqTokenGen, "", protocol.ErrUnauthorized, apiErr.Message)
		}
		return protocol.AdminOAuthConnectorAppDTO{}, apiErr
	}
	var env struct {
		Data protocol.AdminOAuthConnectorAppDTO `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, fmt.Errorf("decode upload connector icon response: %w", err)
	}
	return env.Data, nil
}

func (c *Client) DeleteAdminOAuthAppIcon(ctx context.Context, appID string) (protocol.AdminOAuthConnectorAppDTO, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return protocol.AdminOAuthConnectorAppDTO{}, errors.New("invalid oauth app id")
	}
	var out protocol.AdminOAuthConnectorAppDTO
	err := c.doJSON(ctx, http.MethodDelete, "/v1/admin/oauth-apps/"+url.PathEscape(appID)+"/icon", nil, true, &out)
	return out, err
}

const connectorIconPathPrefix = "/v1/connectors/oauth-apps/"

func canonicalURLOrigin(u *url.URL) (string, string, bool) {
	if u == nil || u.User != nil {
		return "", "", false
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return "", "", false
	}
	port := strings.TrimSpace(u.Port())
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		if strings.Contains(host, ":") {
			return scheme, "[" + host + "]:" + port, true
		}
		return scheme, host + ":" + port, true
	}
	if strings.Contains(host, ":") {
		return scheme, "[" + host + "]", true
	}
	return scheme, host, true
}

func isSafeConnectorIconPath(rawPath string) bool {
	if rawPath == "" || strings.HasPrefix(rawPath, "//") {
		return false
	}
	if strings.ContainsAny(rawPath, "\r\n\x00\\") {
		return false
	}
	if !strings.HasPrefix(rawPath, connectorIconPathPrefix) {
		return false
	}
	for _, seg := range strings.Split(rawPath, "/") {
		if seg == "." || seg == ".." {
			return false
		}
		unesc, err := url.PathUnescape(seg)
		if err != nil {
			return false
		}
		if unesc == "." || unesc == ".." || strings.ContainsAny(unesc, "/\\\r\n\x00") {
			return false
		}
	}
	return true
}

// resolveConnectorIconFetchURL strictly enforces same-origin + /v1/connectors/oauth-apps/ path
// allowlist so Bearer tokens are never sent to external hosts or traversed endpoints.
func resolveConnectorIconFetchURL(baseURL, appID, iconURL string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return "", errors.New("invalid base url for connector icon")
	}
	baseParsed, err := url.Parse(base)
	if err != nil {
		return "", errors.New("invalid base url for connector icon")
	}
	baseScheme, baseHost, ok := canonicalURLOrigin(baseParsed)
	if !ok {
		return "", errors.New("invalid base url origin for connector icon")
	}

	raw := strings.TrimSpace(iconURL)
	if strings.ContainsAny(raw, "\r\n\x00\\") {
		return "", errors.New("invalid connector icon url")
	}
	if raw == "" {
		appID = strings.TrimSpace(appID)
		if appID == "" {
			return "", errors.New("invalid connector icon target")
		}
		return base + connectorIconPathPrefix + url.PathEscape(appID) + "/icon", nil
	}

	if strings.HasPrefix(raw, "/") {
		if strings.HasPrefix(raw, "//") {
			return "", errors.New("cross-origin protocol-relative connector icon url rejected")
		}
		rawPathPart := raw
		if qIdx := strings.IndexAny(rawPathPart, "?#"); qIdx >= 0 {
			rawPathPart = rawPathPart[:qIdx]
		}
		if !isSafeConnectorIconPath(rawPathPart) {
			return "", errors.New("disallowed connector icon path")
		}
		parsed, pErr := url.Parse(raw)
		if pErr != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil {
			return "", errors.New("invalid relative connector icon url")
		}
		if !isSafeConnectorIconPath(parsed.Path) {
			return "", errors.New("disallowed connector icon path")
		}
		rel := parsed.EscapedPath()
		if parsed.RawQuery != "" {
			rel += "?" + parsed.RawQuery
		}
		return base + rel, nil
	}

	parsed, pErr := url.Parse(raw)
	if pErr != nil || parsed.User != nil {
		return "", errors.New("invalid connector icon url")
	}
	scheme, host, ok := canonicalURLOrigin(parsed)
	if !ok || scheme != baseScheme || host != baseHost {
		return "", errors.New("cross-origin connector icon url rejected")
	}
	rawEscPath := parsed.EscapedPath()
	if !isSafeConnectorIconPath(rawEscPath) || !isSafeConnectorIconPath(parsed.Path) {
		return "", errors.New("disallowed connector icon path")
	}
	rel := rawEscPath
	if parsed.RawQuery != "" {
		rel += "?" + parsed.RawQuery
	}
	return base + rel, nil
}

func (c *Client) FetchConnectorIcon(ctx context.Context, appID, iconURL, ifNoneMatch string) (data []byte, contentType string, etag string, notModified bool, err error) {
	targetURL, err := resolveConnectorIconFetchURL(c.BaseURL(), appID, iconURL)
	if err != nil {
		return nil, "", "", false, err
	}
	var reqTokenGen uint64
	attempt := func(forceRefresh bool) (*http.Response, []byte, error) {
		var tok string
		var tErr error
		if forceRefresh {
			res, rErr := c.Refresh(ctx)
			if rErr != nil {
				return nil, nil, rErr
			}
			tok = res.AccessToken
		} else {
			tok, tErr = c.getAccessToken(ctx)
			if tErr != nil {
				return nil, nil, tErr
			}
		}
		reqTokenGen = c.currentTokenGen()
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if reqErr != nil {
			return nil, nil, reqErr
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if strings.TrimSpace(ifNoneMatch) != "" {
			req.Header.Set("If-None-Match", strings.TrimSpace(ifNoneMatch))
		}
		c.applyAcceptLanguage(req)
		resp, doErr := c.httpClient.Do(req)
		if doErr != nil {
			return nil, nil, doErr
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotModified {
			return resp, nil, nil
		}
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, int64(protocol.MaxConnectorIconBytes)+1))
		return resp, raw, rErr
	}

	resp, raw, err := attempt(false)
	if err != nil {
		return nil, "", "", false, err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.HasRefreshToken() {
		resp2, raw2, err2 := attempt(true)
		if err2 != nil {
			return nil, "", "", false, err2
		}
		resp, raw = resp2, raw2
	}
	if resp.StatusCode == http.StatusNotModified {
		return nil, resp.Header.Get("Content-Type"), resp.Header.Get("ETag"), true, nil
	}
	if resp.StatusCode >= 400 {
		apiErr := parseAPIError(resp.StatusCode, raw)
		if apiErr.Code == protocol.ErrAccountDisabled || apiErr.Code == protocol.ErrAccountRejected {
			c.notifyRevokedForGen(reqTokenGen, "", apiErr.Code, apiErr.Message)
		} else if resp.StatusCode == http.StatusUnauthorized {
			c.notifyRevokedForGen(reqTokenGen, "", protocol.ErrUnauthorized, apiErr.Message)
		}
		return nil, "", "", false, apiErr
	}
	if len(raw) > protocol.MaxConnectorIconBytes {
		return nil, "", "", false, &APIError{
			StatusCode: http.StatusRequestEntityTooLarge,
			Code:       protocol.ErrValidation,
			Message:    T("conn_icon.too_large"),
		}
	}
	return raw, resp.Header.Get("Content-Type"), resp.Header.Get("ETag"), false, nil
}

// --- AppState OAuth Connector Icon Cache & Admin Mutations ---

func (s *AppState) bumpConnectorIconVersion() {
	s.mu.Lock()
	s.connIconGen++
	ver := s.connIconGen
	s.mu.Unlock()
	s.dispatch(func() {
		if s.ConnectorIconVersion != nil {
			s.ConnectorIconVersion.Set(ver)
		}
	})
}

func (s *AppState) isCurrentConnIconCacheGen(gen uint64) bool {
	s.mu.RLock()
	ok := s.connIconCacheGen == gen
	s.mu.RUnlock()
	return ok
}

// ClearConnectorIconCache drops both in-memory and SQLite OAuth connector icon caches on logout,
// revocation, or account switch.
func (s *AppState) ClearConnectorIconCache() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.connIconBytes = make(map[string][]byte)
	s.connIconURLs = make(map[string]string)
	s.connIconETags = make(map[string]string)
	s.connIconInFlight = make(map[string]uint64)
	s.connIconCacheGen++
	s.connIconGen++
	ver := s.connIconGen
	store := s.Store
	s.mu.Unlock()
	if store != nil {
		_ = store.ClearConnectorIcons()
	}
	s.dispatch(func() {
		if s.ConnectorIconVersion != nil {
			s.ConnectorIconVersion.Set(ver)
		}
	})
}

func (s *AppState) removeCachedConnectorIcon(appID string) {
	appID = strings.TrimSpace(appID)
	if s == nil || appID == "" {
		return
	}
	s.mu.Lock()
	delete(s.connIconBytes, appID)
	delete(s.connIconURLs, appID)
	delete(s.connIconETags, appID)
	s.connIconGen++
	ver := s.connIconGen
	store := s.Store
	s.mu.Unlock()
	if store != nil {
		_ = store.DeleteConnectorIcon(appID)
	}
	s.dispatch(func() {
		if s.ConnectorIconVersion != nil {
			s.ConnectorIconVersion.Set(ver)
		}
	})
}

// CachedConnectorIconBytes returns cached bytes for (appID, iconURL), hydrating from local SQLite
// immediately on cold-start cache hit when the stored iconURL matches.
func (s *AppState) CachedConnectorIconBytes(appID, iconURL string) ([]byte, bool) {
	appID = strings.TrimSpace(appID)
	iconURL = strings.TrimSpace(iconURL)
	if s == nil || appID == "" || iconURL == "" {
		return nil, false
	}
	s.mu.RLock()
	if s.connIconURLs[appID] == iconURL && len(s.connIconBytes[appID]) > 0 {
		cp := append([]byte(nil), s.connIconBytes[appID]...)
		s.mu.RUnlock()
		return cp, true
	}
	authGen := s.authGen
	cacheGen := s.connIconCacheGen
	store := s.Store
	s.mu.RUnlock()

	if store != nil {
		storedURL, etag, data, err := store.LoadConnectorIcon(appID)
		if err == nil && len(data) > 0 && strings.TrimSpace(storedURL) == iconURL {
			cp := append([]byte(nil), data...)
			s.mu.Lock()
			if s.authGen == authGen && s.connIconCacheGen == cacheGen {
				s.connIconURLs[appID] = iconURL
				s.connIconETags[appID] = etag
				s.connIconBytes[appID] = cp
			}
			s.mu.Unlock()
			return append([]byte(nil), cp...), true
		}
	}
	return nil, false
}

// EnsureConnectorIconLoaded asynchronously fetches and caches an OAuth connector app icon
// (with ETag / 304 validation and SQLite persistence) when not yet cached for iconURL.
func (s *AppState) EnsureConnectorIconLoaded(appID, iconURL string) {
	appID = strings.TrimSpace(appID)
	iconURL = strings.TrimSpace(iconURL)
	if s == nil || appID == "" || iconURL == "" || s.Client == nil {
		return
	}
	if _, ok := s.CachedConnectorIconBytes(appID, iconURL); ok {
		return
	}

	inFlightKey := appID + "|" + iconURL
	s.mu.Lock()
	if s.connIconURLs[appID] == iconURL && len(s.connIconBytes[appID]) > 0 {
		s.mu.Unlock()
		return
	}
	if _, exists := s.connIconInFlight[inFlightKey]; exists {
		s.mu.Unlock()
		return
	}
	ifNoneMatch := s.connIconETags[appID]
	s.connIconInFlightSeq++
	reqToken := s.connIconInFlightSeq
	s.connIconInFlight[inFlightKey] = reqToken
	authGen := s.authGen
	cacheGen := s.connIconCacheGen
	store := s.Store
	s.mu.Unlock()

	if ifNoneMatch == "" && store != nil {
		if _, storedETag, _, err := store.LoadConnectorIcon(appID); err == nil && storedETag != "" {
			ifNoneMatch = storedETag
		}
	}

	go func() {
		defer func() {
			s.mu.Lock()
			if s.connIconInFlight[inFlightKey] == reqToken && s.authGen == authGen && s.connIconCacheGen == cacheGen {
				delete(s.connIconInFlight, inFlightKey)
			}
			s.mu.Unlock()
		}()
		reqCtx, cancelReq, ok := s.deriveSessionRequestContext(s.SessionContext(), authGen)
		if !ok {
			return
		}
		if cancelReq != nil {
			defer cancelReq()
		}
		data, _, etag, notModified, err := s.Client.FetchConnectorIcon(reqCtx, appID, iconURL, ifNoneMatch)
		if !s.isCurrentAuthGen(authGen) || !s.isCurrentConnIconCacheGen(cacheGen) {
			return
		}
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
				shouldRemove := false
				s.mu.RLock()
				if s.authGen == authGen && s.connIconCacheGen == cacheGen {
					curURL := s.connIconURLs[appID]
					shouldRemove = curURL == "" || curURL == iconURL
				}
				s.mu.RUnlock()
				if shouldRemove {
					s.removeCachedConnectorIcon(appID)
				}
			}
			return
		}
		if notModified {
			effectiveETag := strings.TrimSpace(etag)
			if effectiveETag == "" {
				effectiveETag = strings.TrimSpace(ifNoneMatch)
			}
			var existing []byte
			s.mu.RLock()
			if len(s.connIconBytes[appID]) > 0 {
				existing = append([]byte(nil), s.connIconBytes[appID]...)
			}
			s.mu.RUnlock()
			if len(existing) == 0 && store != nil {
				if _, _, storedData, sErr := store.LoadConnectorIcon(appID); sErr == nil && len(storedData) > 0 {
					existing = storedData
				}
			}
			if len(existing) > 0 {
				s.mu.Lock()
				stillCurrent := s.authGen == authGen && s.connIconCacheGen == cacheGen
				if stillCurrent {
					s.connIconURLs[appID] = iconURL
					s.connIconETags[appID] = effectiveETag
					s.connIconBytes[appID] = existing
				}
				s.mu.Unlock()
				if !stillCurrent {
					return
				}
				if store != nil {
					_ = store.SaveConnectorIcon(appID, iconURL, effectiveETag, existing)
				}
				s.bumpConnectorIconVersion()
			}
			return
		}
		if len(data) == 0 {
			return
		}
		cp := append([]byte(nil), data...)
		s.mu.Lock()
		stillCurrent := s.authGen == authGen && s.connIconCacheGen == cacheGen
		if stillCurrent {
			s.connIconURLs[appID] = iconURL
			s.connIconETags[appID] = strings.TrimSpace(etag)
			s.connIconBytes[appID] = cp
		}
		s.mu.Unlock()
		if !stillCurrent {
			return
		}
		if store != nil {
			_ = store.SaveConnectorIcon(appID, iconURL, strings.TrimSpace(etag), cp)
		}
		s.bumpConnectorIconVersion()
	}()
}

// AdminUploadOAuthAppIcon uploads a validated icon for an OAuth connector app, immediately updates
// in-memory and SQLite caches, and refreshes Admin + User connector views.
func (s *AppState) AdminUploadOAuthAppIcon(ctx context.Context, appID, contentType string, data []byte) (protocol.AdminOAuthConnectorAppDTO, error) {
	detectedType, err := ValidateConnectorIconBytes(data)
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = detectedType
	}
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.AdminOAuthConnectorAppDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	dto, err := s.Client.UploadAdminOAuthAppIcon(reqCtx, appID, contentType, data)
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return dto, nil
	}
	s.bumpConnOverviewReqSeq()
	if strings.TrimSpace(dto.IconURL) != "" {
		cp := append([]byte(nil), data...)
		s.mu.Lock()
		s.connIconURLs[dto.ID] = strings.TrimSpace(dto.IconURL)
		s.connIconETags[dto.ID] = ""
		s.connIconBytes[dto.ID] = cp
		s.mu.Unlock()
		if s.Store != nil {
			_ = s.Store.SaveConnectorIcon(dto.ID, strings.TrimSpace(dto.IconURL), "", cp)
		}
		s.bumpConnectorIconVersion()
	}
	_ = s.LoadAdminConnections(reqCtx)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return dto, nil
}

// AdminDeleteOAuthAppIcon removes the custom icon for an OAuth connector app, purges local caches,
// and refreshes Admin + User connector views.
func (s *AppState) AdminDeleteOAuthAppIcon(ctx context.Context, appID string) (protocol.AdminOAuthConnectorAppDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.AdminOAuthConnectorAppDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	dto, err := s.Client.DeleteAdminOAuthAppIcon(reqCtx, appID)
	if err != nil {
		return protocol.AdminOAuthConnectorAppDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) {
		return dto, nil
	}
	s.bumpConnOverviewReqSeq()
	s.removeCachedConnectorIcon(appID)
	_ = s.LoadAdminConnections(reqCtx)
	_, _ = s.LoadConnectionsOverview(reqCtx)
	s.refreshOpenBotConnectorsAsync()
	return dto, nil
}
