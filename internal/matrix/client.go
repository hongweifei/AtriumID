// Package matrix speaks the Application Service and client-server APIs of a Matrix homeserver.
package matrix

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
	"time"

	"github.com/google/uuid"
)

// Config identifies the homeserver and the application service credentials.
type Config struct {
	HomeserverURL   string
	ServerName      string
	ApplicationID   string
	ASToken         string
	SenderLocalpart string
	UserLocalpart   string
	AliasPrefix     string
	AdminURL        string
	AdminToken      string
	Timeout         time.Duration
}

// Error is a homeserver error response.
type Error struct {
	StatusCode int
	Code       string `json:"errcode"`
	Message    string `json:"error"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("matrix: %s (%d): %s", e.Code, e.StatusCode, e.Message)
}

// Is reports whether the error carries the given errcode.
func Is(err error, code string) bool {
	var matrixErr *Error
	return errors.As(err, &matrixErr) && matrixErr.Code == code
}

// Client calls the homeserver with application service privileges.
type Client struct {
	config Config
	http   *http.Client
}

// New builds a client.
func New(cfg Config) *Client {
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = 20 * time.Second
	}
	return &Client{config: cfg, http: &http.Client{Timeout: timeout}}
}

// ServerName is the homeserver name used in identifiers.
func (c *Client) ServerName() string { return c.config.ServerName }

// ASToken exposes the token the homeserver must present on application service callbacks.
func (c *Client) ASToken() string { return c.config.ASToken }

func (c *Client) call(ctx context.Context, method, path string, query url.Values, asUser, body any, out any) error {
	target := strings.TrimSuffix(c.config.HomeserverURL, "/") + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("matrix: marshal body: %w", err)
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return fmt.Errorf("matrix: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.config.ASToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if asUser != "" {
		if query == nil {
			query = url.Values{}
		}
		req.URL.RawQuery = query.Encode()
	}
	response, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("matrix: %s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("matrix: read response: %w", err)
	}
	if response.StatusCode >= 300 {
		matrixErr := &Error{StatusCode: response.StatusCode}
		_ = json.Unmarshal(raw, matrixErr)
		return matrixErr
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("matrix: decode response: %w", err)
		}
	}
	return nil
}

// LocalpartFor derives the deterministic localpart of an account.
func LocalpartFor(prefix string, userID uuid.UUID) string {
	return prefix + strings.ReplaceAll(userID.String(), "-", "")
}

// MatrixUserID renders a fully qualified user identifier.
func MatrixUserID(serverName, localpart string) string {
	return "@" + localpart + ":" + serverName
}

// RoomAlias renders a fully qualified room alias.
func RoomAlias(serverName, prefix, key string) string {
	return "#" + prefix + key + ":" + serverName
}

// Register creates the account. A pre-existing account is reported as success so that a
// replay of the same joiner event converges.
func (c *Client) Register(ctx context.Context, localpart, displayName string) (string, error) {
	body := map[string]any{
		"type":          "m.login.application_service",
		"username":      localpart,
		"displayname":   displayName,
		"inhibit_login": true,
	}
	var out struct {
		UserID string `json:"user_id"`
	}
	err := c.call(ctx, http.MethodPost, "/_matrix/client/v3/register", nil, "", body, &out)
	if err != nil {
		if Is(err, "M_USER_IN_USE") {
			return MatrixUserID(c.config.ServerName, localpart), nil
		}
		return "", err
	}
	return out.UserID, nil
}

// SetDisplayName updates the profile of an account.
func (c *Client) SetDisplayName(ctx context.Context, localpart, displayName string) error {
	query := url.Values{"user_id": {MatrixUserID(c.config.ServerName, localpart)}}
	body := map[string]any{"displayname": displayName}
	return c.call(ctx, http.MethodPut, "/_matrix/client/v3/profile/"+url.PathEscape(MatrixUserID(c.config.ServerName, localpart))+"/displayname", query, localpart, body, nil)
}

// Deactivate disables an account. When the Synapse admin API is configured it is used,
// because application services cannot deactivate accounts managed by an authentication service.
func (c *Client) Deactivate(ctx context.Context, userID string) error {
	if c.config.AdminURL != "" && c.config.AdminToken != "" {
		target := strings.TrimSuffix(c.config.AdminURL, "/") + "/_synapse/admin/v1/deactivate/" + url.PathEscape(userID)
		payload, err := json.Marshal(map[string]any{"erase": false})
		if err != nil {
			return fmt.Errorf("matrix: marshal deactivate: %w", err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
		if err != nil {
			return fmt.Errorf("matrix: build deactivate: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+c.config.AdminToken)
		req.Header.Set("Content-Type", "application/json")
		response, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("matrix: deactivate: %w", err)
		}
		defer response.Body.Close()
		if response.StatusCode == http.StatusNotFound {
			return nil
		}
		if response.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
			return fmt.Errorf("matrix: deactivate status %d: %s", response.StatusCode, strings.TrimSpace(string(raw)))
		}
		return nil
	}
	query := url.Values{"user_id": {userID}}
	body := map[string]any{"auth": map[string]any{"type": "m.login.application_service"}}
	err := c.call(ctx, http.MethodPost, "/_matrix/client/v3/account/deactivate", query, userID, body, nil)
	if Is(err, "M_FORBIDDEN") {
		return err
	}
	return err
}

// CreateRoom provisions a room owned by the application service sender.
func (c *Client) CreateRoom(ctx context.Context, aliasKey, name string, encrypt bool) (string, error) {
	encryption, err := policyEncryption(encrypt)
	if err != nil {
		return "", err
	}
	body := map[string]any{
		"name":            name,
		"preset":          "private_chat",
		"room_alias_name": c.config.AliasPrefix + aliasKey,
		"visibility":      "private",
	}
	if encryption != nil {
		body["initial_state"] = []any{
			map[string]any{"type": "m.room.encryption", "state_key": "", "content": encryption},
		}
	}
	query := url.Values{"user_id": {MatrixUserID(c.config.ServerName, c.config.SenderLocalpart)}}
	var out struct {
		RoomID string `json:"room_id"`
	}
	if err := c.call(ctx, http.MethodPost, "/_matrix/client/v3/createRoom", query, c.config.SenderLocalpart, body, &out); err != nil {
		return "", err
	}
	if out.RoomID == "" {
		return "", errors.New("matrix: createRoom returned no room_id")
	}
	return out.RoomID, nil
}

func policyEncryption(encrypt bool) (map[string]any, error) {
	if !encrypt {
		return nil, nil
	}
	return map[string]any{
		"algorithm":            "m.megolm.v1.aes-sha2",
		"rotation_period_ms":   604800000,
		"rotation_period_msgs": 100,
	}, nil
}

// PutState writes a state event as the application service sender.
func (c *Client) PutState(ctx context.Context, roomID, eventType, stateKey string, content any) error {
	path := "/_matrix/client/v3/rooms/" + url.PathEscape(roomID) + "/state/" + url.PathEscape(eventType)
	if stateKey != "" {
		path += "/" + url.PathEscape(stateKey)
	}
	query := url.Values{"user_id": {MatrixUserID(c.config.ServerName, c.config.SenderLocalpart)}}
	return c.call(ctx, http.MethodPut, path, query, c.config.SenderLocalpart, content, nil)
}

// Invite invites an account to a room.
func (c *Client) Invite(ctx context.Context, roomID, userID string) error {
	query := url.Values{"user_id": {MatrixUserID(c.config.ServerName, c.config.SenderLocalpart)}}
	body := map[string]any{"user_id": userID}
	err := c.call(ctx, http.MethodPost, "/_matrix/client/v3/rooms/"+url.PathEscape(roomID)+"/invite", query, c.config.SenderLocalpart, body, nil)
	if Is(err, "M_FORBIDDEN") {
		return nil
	}
	return err
}

// Join makes an account join a room through the application service.
func (c *Client) Join(ctx context.Context, roomID, localpart string) error {
	userID := MatrixUserID(c.config.ServerName, localpart)
	query := url.Values{"user_id": {userID}}
	err := c.call(ctx, http.MethodPost, "/_matrix/client/v3/join/"+url.PathEscape(roomID), query, localpart, map[string]any{}, nil)
	if Is(err, "M_FORBIDDEN") {
		return nil
	}
	return err
}

// ResolveAlias resolves a room alias to its room identifier.
func (c *Client) ResolveAlias(ctx context.Context, alias string) (string, error) {
	var out struct {
		RoomID string `json:"room_id"`
	}
	path := "/_matrix/client/v3/directory/room/" + url.PathEscape(alias)
	if err := c.call(ctx, http.MethodGet, path, nil, "", nil, &out); err != nil {
		return "", err
	}
	if out.RoomID == "" {
		return "", errors.New("matrix: alias resolved to no room")
	}
	return out.RoomID, nil
}

// SpaceAliasKey derives the globally unique alias localpart of a space.
func SpaceAliasKey(spaceID uuid.UUID) string { return strings.ReplaceAll(spaceID.String(), "-", "") }

// SpaceIDFromAlias recovers the space identifier from a room alias.
func SpaceIDFromAlias(alias string) (uuid.UUID, bool) {
	trimmed := strings.TrimPrefix(alias, "#")
	if index := strings.IndexByte(trimmed, ':'); index >= 0 {
		trimmed = trimmed[:index]
	}
	trimmed = strings.TrimPrefix(trimmed, "atrium-")
	if len(trimmed) != 32 {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(trimmed)
	if err != nil {
		return uuid.Nil, false
	}
	return id, true
}
