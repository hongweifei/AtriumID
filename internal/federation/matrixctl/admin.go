package matrixctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// AdminError is a non-2xx response from the Synapse Admin API. Body contains
// a short, whitespace-collapsed copy of the response payload.
type AdminError struct {
	StatusCode int
	Code       string
	Message    string
	Body       string
}

func (e *AdminError) Error() string {
	detail := e.Message
	if detail == "" {
		detail = e.Body
	}
	if e.Code != "" {
		if detail == "" {
			detail = e.Code
		} else {
			detail = e.Code + ": " + detail
		}
	}
	if detail == "" {
		detail = http.StatusText(e.StatusCode)
	}
	return fmt.Sprintf("matrixctl: synapse admin HTTP %d: %s", e.StatusCode, detail)
}

func newAdminError(status int, raw []byte) *AdminError {
	adminErr := &AdminError{StatusCode: status, Body: truncate(string(raw), 256)}
	var payload struct {
		Code    string `json:"errcode"`
		Message string `json:"error"`
	}
	if err := json.Unmarshal(raw, &payload); err == nil {
		adminErr.Code = payload.Code
		adminErr.Message = payload.Message
	}
	return adminErr
}

// ServerVersion returns the Synapse server and Python versions.
func (m *Manager) ServerVersion(ctx context.Context) (ServerVersion, error) {
	var version ServerVersion
	err := m.adminRequest(ctx, http.MethodGet, "/_synapse/admin/v1/server_version", nil, nil, &version)
	if err != nil {
		return ServerVersion{}, err
	}
	if strings.TrimSpace(version.ServerVersion) == "" {
		return ServerVersion{}, errors.New("matrixctl: server version response has no server_version")
	}
	return version, nil
}

// Users lists local accounts, optionally filtered by search_term. An empty
// from starts at the beginning; limit 0 defaults to 100.
func (m *Manager) Users(ctx context.Context, search string, from, limit int) (UserPage, error) {
	query, err := pageQuery(from, limit)
	if err != nil {
		return UserPage{}, err
	}
	if search != "" {
		query.Set("search_term", search)
	}
	var page UserPage
	if err := m.adminRequest(ctx, http.MethodGet, "/_synapse/admin/v2/users", query, nil, &page); err != nil {
		return UserPage{}, fmt.Errorf("matrixctl: list users: %w", err)
	}
	return page, nil
}

// DeactivateUser deactivates an account and optionally erases its data.
func (m *Manager) DeactivateUser(ctx context.Context, userID string, erase bool) error {
	if err := validateUser(userID); err != nil {
		return err
	}
	body := struct {
		Erase bool `json:"erase"`
	}{Erase: erase}
	path := "/_synapse/admin/v1/deactivate/" + url.PathEscape(userID)
	if err := m.adminRequest(ctx, http.MethodPost, path, nil, body, nil); err != nil {
		return fmt.Errorf("matrixctl: deactivate %s: %w", userID, err)
	}
	return nil
}

// Rooms lists rooms, optionally filtered by search_term. An empty from starts
// at the beginning; limit 0 defaults to 100.
func (m *Manager) Rooms(ctx context.Context, search string, from, limit int) (RoomPage, error) {
	query, err := pageQuery(from, limit)
	if err != nil {
		return RoomPage{}, err
	}
	if search != "" {
		query.Set("search_term", search)
	}
	var page RoomPage
	if err := m.adminRequest(ctx, http.MethodGet, "/_synapse/admin/v1/rooms", query, nil, &page); err != nil {
		return RoomPage{}, fmt.Errorf("matrixctl: list rooms: %w", err)
	}
	return page, nil
}

// DeleteRoom deletes a room, optionally blocking it and purging its history.
func (m *Manager) DeleteRoom(ctx context.Context, roomID string, block, purge bool) error {
	if err := validateRoom(roomID); err != nil {
		return err
	}
	query := url.Values{
		"block": {strconv.FormatBool(block)},
		"purge": {strconv.FormatBool(purge)},
	}
	path := "/_synapse/admin/v1/rooms/" + url.PathEscape(roomID)
	if err := m.adminRequest(ctx, http.MethodDelete, path, query, nil, nil); err != nil {
		return fmt.Errorf("matrixctl: delete room %s: %w", roomID, err)
	}
	return nil
}

// Media lists media for a server. An empty serverName uses Config.ServerName;
// limit 0 defaults to 100.
func (m *Manager) Media(ctx context.Context, serverName string, from, limit int) (MediaPage, error) {
	serverName = strings.TrimSpace(serverName)
	if serverName == "" {
		serverName = m.serverName
	}
	if serverName == "" {
		return MediaPage{}, errors.New("matrixctl: server name is required")
	}
	if strings.ContainsAny(serverName, "/?#") {
		return MediaPage{}, fmt.Errorf("matrixctl: %q is not a valid server name", serverName)
	}
	query, err := pageQuery(from, limit)
	if err != nil {
		return MediaPage{}, err
	}
	path := "/_synapse/admin/v1/media/" + url.PathEscape(serverName)
	var page MediaPage
	if err := m.adminRequest(ctx, http.MethodGet, path, query, nil, &page); err != nil {
		return MediaPage{}, fmt.Errorf("matrixctl: list media: %w", err)
	}
	return page, nil
}

// PurgeMediaCache deletes cached remote media last accessed before the given
// time and returns the number of deleted items.
func (m *Manager) PurgeMediaCache(ctx context.Context, before time.Time) (int64, error) {
	if before.IsZero() {
		return 0, errors.New("matrixctl: purge cutoff time is required")
	}
	query := url.Values{"before_ts": {strconv.FormatInt(before.UnixMilli(), 10)}}
	var response struct {
		Deleted *int64 `json:"deleted"`
	}
	if err := m.adminRequest(ctx, http.MethodPost, "/_synapse/admin/v1/purge_media_cache", query, nil, &response); err != nil {
		return 0, fmt.Errorf("matrixctl: purge media cache: %w", err)
	}
	if response.Deleted == nil {
		return 0, errors.New("matrixctl: purge media cache response has no deleted count")
	}
	return *response.Deleted, nil
}

func (m *Manager) adminRequest(ctx context.Context, method, path string, query url.Values, body, out any) error {
	if !m.adminConfigured() {
		return ErrAdminNotConfigured
	}
	target := m.adminURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("matrixctl: encode request: %w", err)
		}
		payload = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return fmt.Errorf("matrixctl: build request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+m.adminToken)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := m.http.Do(request)
	if err != nil {
		return fmt.Errorf("matrixctl: %s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxAdminResponse+1))
	if err != nil {
		return fmt.Errorf("matrixctl: read response: %w", err)
	}
	if len(raw) > maxAdminResponse {
		return fmt.Errorf("matrixctl: %s %s: response exceeds %d bytes", method, path, maxAdminResponse)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return newAdminError(response.StatusCode, raw)
	}
	if out == nil {
		return nil
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return fmt.Errorf("matrixctl: %s %s: empty response body", method, path)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("matrixctl: decode %s %s response: %w", method, path, err)
	}
	return nil
}
