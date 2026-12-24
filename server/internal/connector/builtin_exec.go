package connector

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/eloxt/fairy/server/internal/mcpclient"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/shared/protocol"
)

type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("upstream HTTP %d: %s", e.Status, truncateRunes(e.Body, 240))
}

func (s *Service) doAuthorizedJSON(ctx context.Context, userID string, ck protocol.OAuthConnectorKey, method, endpoint string, body any, extraHeaders map[string]string) ([]byte, error) {
	runOnce := func(forceRefresh bool) ([]byte, int, error) {
		token, err := s.getValidAccessToken(ctx, userID, ck, forceRefresh)
		if err != nil {
			return nil, 0, err
		}
		var bodyReader *bytes.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				return nil, 0, err
			}
			bodyReader = bytes.NewReader(b)
		} else {
			bodyReader = bytes.NewReader(nil)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		resp, err := s.oauthHTTP.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()

		raw, err := ssrfguard.ReadLimitedBody(resp.Body, ssrfguard.DefaultMaxResponseBytes)
		if err != nil {
			return nil, resp.StatusCode, err
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return raw, resp.StatusCode, &apiError{Status: resp.StatusCode, Body: string(raw)}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return raw, resp.StatusCode, &apiError{Status: resp.StatusCode, Body: string(raw)}
		}
		return raw, resp.StatusCode, nil
	}

	raw, status, err := runOnce(false)
	if err != nil && status == http.StatusUnauthorized {
		// Retry once after forced token refresh.
		raw, status, err = runOnce(true)
		if err != nil && status == http.StatusUnauthorized {
			s.markConnectionNeedsReauth(ctx, userID, ck, "授权已失效，请重新连接")
			return nil, fmt.Errorf("%s 授权已失效，请前往「设置 → 连接」重新连接", ck)
		}
	}
	return raw, err
}

// executeBuiltinTool runs a curated OAuth connector tool (read or approved write).
// Returns (llmContent, humanResultSummary, error).
func (s *Service) executeBuiltinTool(ctx context.Context, userID string, spec BuiltinToolSpec, rawArgs json.RawMessage, operationID string) (string, string, error) {
	args := parseArgsMap(rawArgs)

	switch spec.Name {
	// --- Google Calendar ---
	case "google_calendar_list_events":
		calID := stringArg(args, "calendar_id")
		if calID == "" {
			calID = "primary"
		}
		q := url.Values{}
		q.Set("singleEvents", "true")
		q.Set("orderBy", "startTime")
		maxRes := intArg(args, "max_results", 20)
		if maxRes <= 0 || maxRes > 50 {
			maxRes = 20
		}
		q.Set("maxResults", strconv.Itoa(maxRes))
		if v := stringArg(args, "time_min"); v != "" {
			q.Set("timeMin", v)
		}
		if v := stringArg(args, "time_max"); v != "" {
			q.Set("timeMax", v)
		}
		ep := fmt.Sprintf("%s/calendars/%s/events?%s", strings.TrimRight(s.endpoints.GoogleCalendarBaseURL, "/"), url.PathEscape(calID), q.Encode())
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGoogleCalendar, http.MethodGet, ep, nil, nil)
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已获取 Google 日历日程", nil

	case "google_calendar_search_events":
		query := stringArg(args, "query")
		if query == "" {
			return "", "", errors.New("query is required")
		}
		calID := stringArg(args, "calendar_id")
		if calID == "" {
			calID = "primary"
		}
		q := url.Values{}
		q.Set("q", query)
		q.Set("singleEvents", "true")
		maxRes := intArg(args, "max_results", 20)
		if maxRes <= 0 || maxRes > 50 {
			maxRes = 20
		}
		q.Set("maxResults", strconv.Itoa(maxRes))
		ep := fmt.Sprintf("%s/calendars/%s/events?%s", strings.TrimRight(s.endpoints.GoogleCalendarBaseURL, "/"), url.PathEscape(calID), q.Encode())
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGoogleCalendar, http.MethodGet, ep, nil, nil)
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已搜索 Google 日历日程", nil

	case "google_calendar_get_event":
		eventID := stringArg(args, "event_id")
		if eventID == "" {
			return "", "", errors.New("event_id is required")
		}
		calID := stringArg(args, "calendar_id")
		if calID == "" {
			calID = "primary"
		}
		ep := fmt.Sprintf("%s/calendars/%s/events/%s", strings.TrimRight(s.endpoints.GoogleCalendarBaseURL, "/"), url.PathEscape(calID), url.PathEscape(eventID))
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGoogleCalendar, http.MethodGet, ep, nil, nil)
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已读取日程详情", nil

	case "google_calendar_create_event":
		summary := stringArg(args, "summary")
		startTime := stringArg(args, "start_time")
		endTime := stringArg(args, "end_time")
		if summary == "" || startTime == "" || endTime == "" {
			return "", "", errors.New("summary, start_time, and end_time are required")
		}
		calID := stringArg(args, "calendar_id")
		if calID == "" {
			calID = "primary"
		}
		payload := map[string]any{
			"summary": summary,
			"start":   map[string]any{"dateTime": startTime},
			"end":     map[string]any{"dateTime": endTime},
		}
		if loc := stringArg(args, "location"); loc != "" {
			payload["location"] = loc
		}
		if desc := stringArg(args, "description"); desc != "" {
			payload["description"] = desc
		}
		if attendees := stringSliceArg(args, "attendees"); len(attendees) > 0 {
			attObjs := make([]map[string]string, 0, len(attendees))
			for _, email := range attendees {
				attObjs = append(attObjs, map[string]string{"email": email})
			}
			payload["attendees"] = attObjs
		}
		if operationID != "" {
			payload["extendedProperties"] = map[string]any{
				"private": map[string]string{"fairy_operation_id": operationID},
			}
		}
		hdrs := idempotencyHeaders(operationID)
		ep := fmt.Sprintf("%s/calendars/%s/events", strings.TrimRight(s.endpoints.GoogleCalendarBaseURL, "/"), url.PathEscape(calID))
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGoogleCalendar, http.MethodPost, ep, payload, hdrs)
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), fmt.Sprintf("已创建日程「%s」", truncateRunes(summary, 48)), nil

	case "google_calendar_update_event":
		eventID := stringArg(args, "event_id")
		if eventID == "" {
			return "", "", errors.New("event_id is required")
		}
		calID := stringArg(args, "calendar_id")
		if calID == "" {
			calID = "primary"
		}
		payload := map[string]any{}
		if v := stringArg(args, "summary"); v != "" {
			payload["summary"] = v
		}
		if v := stringArg(args, "start_time"); v != "" {
			payload["start"] = map[string]any{"dateTime": v}
		}
		if v := stringArg(args, "end_time"); v != "" {
			payload["end"] = map[string]any{"dateTime": v}
		}
		if v := stringArg(args, "location"); v != "" {
			payload["location"] = v
		}
		if v := stringArg(args, "description"); v != "" {
			payload["description"] = v
		}
		ep := fmt.Sprintf("%s/calendars/%s/events/%s", strings.TrimRight(s.endpoints.GoogleCalendarBaseURL, "/"), url.PathEscape(calID), url.PathEscape(eventID))
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGoogleCalendar, http.MethodPatch, ep, payload, idempotencyHeaders(operationID))
		if err != nil {
			return "", "", err
		}
		label := stringArg(args, "summary")
		if label == "" {
			label = eventID
		}
		return mcpclient.TruncateToolOutput(string(raw)), fmt.Sprintf("已更新日程「%s」", truncateRunes(label, 48)), nil

	case "google_calendar_delete_event":
		eventID := stringArg(args, "event_id")
		if eventID == "" {
			return "", "", errors.New("event_id is required")
		}
		calID := stringArg(args, "calendar_id")
		if calID == "" {
			calID = "primary"
		}
		ep := fmt.Sprintf("%s/calendars/%s/events/%s", strings.TrimRight(s.endpoints.GoogleCalendarBaseURL, "/"), url.PathEscape(calID), url.PathEscape(eventID))
		_, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGoogleCalendar, http.MethodDelete, ep, nil, idempotencyHeaders(operationID))
		if err != nil {
			return "", "", err
		}
		label := stringArg(args, "summary")
		if label == "" {
			label = eventID
		}
		return fmt.Sprintf(`{"deleted":true,"event_id":%q}`, eventID), fmt.Sprintf("已删除日程「%s」", truncateRunes(label, 48)), nil

	// --- Gmail ---
	case "gmail_search_messages":
		query := stringArg(args, "query")
		if query == "" {
			return "", "", errors.New("query is required")
		}
		maxRes := intArg(args, "max_results", 10)
		if maxRes <= 0 || maxRes > 30 {
			maxRes = 10
		}
		q := url.Values{}
		q.Set("q", query)
		q.Set("maxResults", strconv.Itoa(maxRes))
		ep := fmt.Sprintf("%s/users/me/messages?%s", strings.TrimRight(s.endpoints.GoogleGmailBaseURL, "/"), q.Encode())
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGoogleGmail, http.MethodGet, ep, nil, nil)
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已搜索 Gmail 邮件", nil

	case "gmail_get_message":
		msgID := stringArg(args, "message_id")
		if msgID == "" {
			return "", "", errors.New("message_id is required")
		}
		ep := fmt.Sprintf("%s/users/me/messages/%s?format=full", strings.TrimRight(s.endpoints.GoogleGmailBaseURL, "/"), url.PathEscape(msgID))
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGoogleGmail, http.MethodGet, ep, nil, nil)
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已读取 Gmail 邮件", nil

	case "gmail_create_draft", "gmail_send_message":
		to := sanitizeEmailHeader(stringArg(args, "to"))
		subject := sanitizeEmailHeader(stringArg(args, "subject"))
		body := stringArg(args, "body")
		cc := sanitizeEmailHeader(stringArg(args, "cc"))
		if to == "" || subject == "" {
			return "", "", errors.New("to and subject are required")
		}
		var mimeBuf strings.Builder
		mimeBuf.WriteString("To: " + to + "\r\n")
		if cc != "" {
			mimeBuf.WriteString("Cc: " + cc + "\r\n")
		}
		mimeBuf.WriteString("Subject: " + subject + "\r\n")
		if operationID != "" {
			mimeBuf.WriteString("X-Fairy-Operation-ID: " + sanitizeEmailHeader(operationID) + "\r\n")
		}
		mimeBuf.WriteString("Content-Type: text/plain; charset=UTF-8\r\n\r\n")
		mimeBuf.WriteString(body)
		encoded := base64.RawURLEncoding.EncodeToString([]byte(mimeBuf.String()))

		if spec.Name == "gmail_create_draft" {
			ep := fmt.Sprintf("%s/users/me/drafts", strings.TrimRight(s.endpoints.GoogleGmailBaseURL, "/"))
			payload := map[string]any{"message": map[string]any{"raw": encoded}}
			raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGoogleGmail, http.MethodPost, ep, payload, idempotencyHeaders(operationID))
			if err != nil {
				return "", "", err
			}
			return mcpclient.TruncateToolOutput(string(raw)), fmt.Sprintf("已创建发往 %s 的邮件草稿", to), nil
		}
		ep := fmt.Sprintf("%s/users/me/messages/send", strings.TrimRight(s.endpoints.GoogleGmailBaseURL, "/"))
		payload := map[string]any{"raw": encoded}
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGoogleGmail, http.MethodPost, ep, payload, idempotencyHeaders(operationID))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), fmt.Sprintf("已发送邮件至 %s（%s）", to, truncateRunes(subject, 36)), nil

	// --- Notion ---
	case "notion_search":
		query := stringArg(args, "query")
		pageSize := intArg(args, "page_size", 10)
		if pageSize <= 0 || pageSize > 50 {
			pageSize = 10
		}
		ep := fmt.Sprintf("%s/search", strings.TrimRight(s.endpoints.NotionAPIBaseURL, "/"))
		payload := map[string]any{"query": query, "page_size": pageSize}
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorNotion, http.MethodPost, ep, payload, notionHeaders(""))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已搜索 Notion", nil

	case "notion_get_page":
		pageID := stringArg(args, "page_id")
		if pageID == "" {
			return "", "", errors.New("page_id is required")
		}
		ep := fmt.Sprintf("%s/pages/%s", strings.TrimRight(s.endpoints.NotionAPIBaseURL, "/"), url.PathEscape(pageID))
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorNotion, http.MethodGet, ep, nil, notionHeaders(""))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已读取 Notion 页面", nil

	case "notion_query_database":
		dbID := stringArg(args, "database_id")
		if dbID == "" {
			return "", "", errors.New("database_id is required")
		}
		pageSize := intArg(args, "page_size", 20)
		if pageSize <= 0 || pageSize > 50 {
			pageSize = 20
		}
		ep := fmt.Sprintf("%s/databases/%s/query", strings.TrimRight(s.endpoints.NotionAPIBaseURL, "/"), url.PathEscape(dbID))
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorNotion, http.MethodPost, ep, map[string]any{"page_size": pageSize}, notionHeaders(""))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已查询 Notion 数据库", nil

	case "notion_create_page":
		parentID := stringArg(args, "parent_id")
		title := stringArg(args, "title")
		if parentID == "" || title == "" {
			return "", "", errors.New("parent_id and title are required")
		}
		parentType := stringArg(args, "parent_type")
		if parentType != "database_id" {
			parentType = "page_id"
		}
		payload := map[string]any{
			"parent": map[string]string{parentType: parentID},
			"properties": map[string]any{
				"title": map[string]any{
					"title": []map[string]any{
						{"text": map[string]string{"content": title}},
					},
				},
			},
		}
		if content := stringArg(args, "content"); content != "" {
			payload["children"] = []map[string]any{
				{
					"object": "block",
					"type":   "paragraph",
					"paragraph": map[string]any{
						"rich_text": []map[string]any{
							{"type": "text", "text": map[string]string{"content": content}},
						},
					},
				},
			}
		}
		ep := fmt.Sprintf("%s/pages", strings.TrimRight(s.endpoints.NotionAPIBaseURL, "/"))
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorNotion, http.MethodPost, ep, payload, notionHeaders(operationID))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), fmt.Sprintf("已在 Notion 创建页面「%s」", truncateRunes(title, 48)), nil

	case "notion_append_blocks":
		pageID := stringArg(args, "page_id")
		content := stringArg(args, "content")
		if pageID == "" || content == "" {
			return "", "", errors.New("page_id and content are required")
		}
		payload := map[string]any{
			"children": []map[string]any{
				{
					"object": "block",
					"type":   "paragraph",
					"paragraph": map[string]any{
						"rich_text": []map[string]any{
							{"type": "text", "text": map[string]string{"content": content}},
						},
					},
				},
			},
		}
		ep := fmt.Sprintf("%s/blocks/%s/children", strings.TrimRight(s.endpoints.NotionAPIBaseURL, "/"), url.PathEscape(pageID))
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorNotion, http.MethodPatch, ep, payload, notionHeaders(operationID))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已向 Notion 页面追加内容", nil

	case "notion_update_page_properties":
		pageID := stringArg(args, "page_id")
		props, _ := args["properties"].(map[string]any)
		if pageID == "" || len(props) == 0 {
			return "", "", errors.New("page_id and properties are required")
		}
		ep := fmt.Sprintf("%s/pages/%s", strings.TrimRight(s.endpoints.NotionAPIBaseURL, "/"), url.PathEscape(pageID))
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorNotion, http.MethodPatch, ep, map[string]any{"properties": props}, notionHeaders(operationID))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已更新 Notion 页面属性", nil

	// --- GitHub ---
	case "github_search_issues":
		query := stringArg(args, "query")
		if query == "" {
			return "", "", errors.New("query is required")
		}
		perPage := intArg(args, "per_page", 10)
		if perPage <= 0 || perPage > 30 {
			perPage = 10
		}
		q := url.Values{}
		q.Set("q", query)
		q.Set("per_page", strconv.Itoa(perPage))
		ep := fmt.Sprintf("%s/search/issues?%s", strings.TrimRight(s.endpoints.GitHubAPIBaseURL, "/"), q.Encode())
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGitHub, http.MethodGet, ep, nil, githubHeaders(""))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已搜索 GitHub Issue", nil

	case "github_list_prs":
		owner := stringArg(args, "owner")
		repo := stringArg(args, "repo")
		if owner == "" || repo == "" {
			return "", "", errors.New("owner and repo are required")
		}
		state := stringArg(args, "state")
		if state == "" {
			state = "open"
		}
		perPage := intArg(args, "per_page", 10)
		if perPage <= 0 || perPage > 30 {
			perPage = 10
		}
		q := url.Values{}
		q.Set("state", state)
		q.Set("per_page", strconv.Itoa(perPage))
		ep := fmt.Sprintf("%s/repos/%s/%s/pulls?%s", strings.TrimRight(s.endpoints.GitHubAPIBaseURL, "/"), url.PathEscape(owner), url.PathEscape(repo), q.Encode())
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGitHub, http.MethodGet, ep, nil, githubHeaders(""))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已获取 Pull Request 列表", nil

	case "github_get_issue_or_pr":
		owner := stringArg(args, "owner")
		repo := stringArg(args, "repo")
		num := intArg(args, "number", 0)
		if owner == "" || repo == "" || num <= 0 {
			return "", "", errors.New("owner, repo, and positive number are required")
		}
		ep := fmt.Sprintf("%s/repos/%s/%s/issues/%d", strings.TrimRight(s.endpoints.GitHubAPIBaseURL, "/"), url.PathEscape(owner), url.PathEscape(repo), num)
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGitHub, http.MethodGet, ep, nil, githubHeaders(""))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已读取 GitHub 详情", nil

	case "github_list_notifications":
		q := url.Values{}
		if boolArg(args, "all", false) {
			q.Set("all", "true")
		}
		perPage := intArg(args, "per_page", 20)
		if perPage <= 0 || perPage > 50 {
			perPage = 20
		}
		q.Set("per_page", strconv.Itoa(perPage))
		ep := fmt.Sprintf("%s/notifications?%s", strings.TrimRight(s.endpoints.GitHubAPIBaseURL, "/"), q.Encode())
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGitHub, http.MethodGet, ep, nil, githubHeaders(""))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已查看 GitHub 通知", nil

	case "github_get_file_content":
		owner := stringArg(args, "owner")
		repo := stringArg(args, "repo")
		path := strings.TrimPrefix(stringArg(args, "path"), "/")
		if owner == "" || repo == "" || path == "" {
			return "", "", errors.New("owner, repo, and path are required")
		}
		ep := fmt.Sprintf("%s/repos/%s/%s/contents/%s", strings.TrimRight(s.endpoints.GitHubAPIBaseURL, "/"), url.PathEscape(owner), url.PathEscape(repo), escapePathSegments(path))
		if ref := stringArg(args, "ref"); ref != "" {
			ep += "?ref=" + url.QueryEscape(ref)
		}
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGitHub, http.MethodGet, ep, nil, githubHeaders(""))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), "已读取 GitHub 文件", nil

	case "github_create_issue":
		owner := stringArg(args, "owner")
		repo := stringArg(args, "repo")
		title := stringArg(args, "title")
		if owner == "" || repo == "" || title == "" {
			return "", "", errors.New("owner, repo, and title are required")
		}
		payload := map[string]any{"title": title}
		if body := stringArg(args, "body"); body != "" {
			payload["body"] = body
		}
		if labels := stringSliceArg(args, "labels"); len(labels) > 0 {
			payload["labels"] = labels
		}
		ep := fmt.Sprintf("%s/repos/%s/%s/issues", strings.TrimRight(s.endpoints.GitHubAPIBaseURL, "/"), url.PathEscape(owner), url.PathEscape(repo))
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGitHub, http.MethodPost, ep, payload, githubHeaders(operationID))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), fmt.Sprintf("已在 %s/%s 创建 Issue「%s」", owner, repo, truncateRunes(title, 40)), nil

	case "github_create_comment":
		owner := stringArg(args, "owner")
		repo := stringArg(args, "repo")
		num := intArg(args, "number", 0)
		body := stringArg(args, "body")
		if owner == "" || repo == "" || num <= 0 || body == "" {
			return "", "", errors.New("owner, repo, positive number, and body are required")
		}
		ep := fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments", strings.TrimRight(s.endpoints.GitHubAPIBaseURL, "/"), url.PathEscape(owner), url.PathEscape(repo), num)
		raw, err := s.doAuthorizedJSON(ctx, userID, protocol.ConnectorGitHub, http.MethodPost, ep, map[string]any{"body": body}, githubHeaders(operationID))
		if err != nil {
			return "", "", err
		}
		return mcpclient.TruncateToolOutput(string(raw)), fmt.Sprintf("已在 %s/%s#%d 发表评论", owner, repo, num), nil

	default:
		return "", "", fmt.Errorf("unsupported built-in tool %q", spec.Name)
	}
}

func idempotencyHeaders(operationID string) map[string]string {
	if operationID == "" {
		return nil
	}
	return map[string]string{"X-Idempotency-Key": operationID}
}

func notionHeaders(operationID string) map[string]string {
	h := map[string]string{"Notion-Version": "2022-06-28"}
	if operationID != "" {
		h["X-Idempotency-Key"] = operationID
	}
	return h
}

func githubHeaders(operationID string) map[string]string {
	h := map[string]string{
		"Accept":     "application/vnd.github+json",
		"User-Agent": "Fairy-Cloud/2.2",
	}
	if operationID != "" {
		h["X-Idempotency-Key"] = operationID
	}
	return h
}

func sanitizeEmailHeader(v string) string {
	return strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(v))
}

func escapePathSegments(p string) string {
	parts := strings.Split(p, "/")
	for i, seg := range parts {
		parts[i] = url.PathEscape(seg)
	}
	return strings.Join(parts, "/")
}
