package matrixctl

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ServiceStatus is one compose service as reported by the control script.
type ServiceStatus struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Health string `json:"health"`
}

// Status is the control script's view of the deployment, the authoritative
// source for service state.
type Status struct {
	Configured          bool            `json:"configured"`
	Running             bool            `json:"running"`
	Degraded            bool            `json:"degraded"`
	ConfigHash          string          `json:"config_hash"`
	DesiredHash         string          `json:"desired_hash"`
	Drift               bool            `json:"drift"`
	SynapseVersion      string          `json:"synapse_version"`
	SynapseVersionError string          `json:"synapse_version_error,omitempty"`
	MASVersion          string          `json:"mas_version"`
	Services            []ServiceStatus `json:"services"`
	SyncPending         int64           `json:"sync_pending"`
	SyncDeadLetters     int64           `json:"sync_dead_letters"`
	LastSyncAt          *time.Time      `json:"last_sync_at"`
}

// ApplyResult reports what the control script changed.
type ApplyResult struct {
	Changed    []string        `json:"changed"`
	Recreated  []string        `json:"recreated"`
	ConfigHash string          `json:"config_hash"`
	Health     []ServiceStatus `json:"health"`
}

// ServerVersion is the Synapse version endpoint response.
type ServerVersion struct {
	ServerVersion string `json:"server_version"`
	PythonVersion string `json:"python_version"`
}

// User is a Synapse account as returned by the v2 admin listing.
type User struct {
	Name         string `json:"name"`
	DisplayName  string `json:"displayname"`
	AvatarURL    string `json:"avatar_url"`
	Admin        bool   `json:"admin"`
	Guest        bool   `json:"is_guest"`
	Deactivated  bool   `json:"deactivated"`
	Erased       bool   `json:"erased"`
	ShadowBanned bool   `json:"shadow_banned"`
	Locked       bool   `json:"locked"`
	AppServiceID string `json:"appservice_id"`
	UserType     string `json:"user_type"`
	CreationTS   int64  `json:"creation_ts"`
	LastSeenTS   int64  `json:"last_seen_ts"`
}

// UserPage is one page of local accounts. NextToken is empty on the last page.
type UserPage struct {
	Users     []User `json:"users"`
	NextToken string `json:"next_token"`
	Total     int    `json:"total"`
}

// UnmarshalJSON accepts Synapse's pagination token as a JSON string or number.
func (p *UserPage) UnmarshalJSON(data []byte) error {
	var wire struct {
		Users     []User          `json:"users"`
		NextToken json.RawMessage `json:"next_token"`
		Total     int             `json:"total"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	token, err := decodeToken(wire.NextToken)
	if err != nil {
		return fmt.Errorf("next_token: %w", err)
	}
	p.Users, p.NextToken, p.Total = wire.Users, token, wire.Total
	return nil
}

// Room is a Synapse room as returned by the admin room listing.
type Room struct {
	RoomID             string `json:"room_id"`
	Name               string `json:"name"`
	CanonicalAlias     string `json:"canonical_alias"`
	JoinedMembers      int    `json:"joined_members"`
	JoinedLocalMembers int    `json:"joined_local_members"`
	Version            string `json:"version"`
	Creator            string `json:"creator"`
	Encryption         string `json:"encryption"`
	Federatable        bool   `json:"federatable"`
	Public             bool   `json:"public"`
	JoinRules          string `json:"join_rules"`
	GuestAccess        string `json:"guest_access"`
	HistoryVisibility  string `json:"history_visibility"`
	StateEvents        int    `json:"state_events"`
	RoomType           string `json:"room_type"`
}

// RoomPage is one page of rooms. NextBatch is empty on the last page.
type RoomPage struct {
	Rooms      []Room `json:"rooms"`
	NextBatch  string `json:"next_batch"`
	TotalRooms int    `json:"total_rooms"`
}

// UnmarshalJSON accepts Synapse's pagination token as a JSON string or number.
func (p *RoomPage) UnmarshalJSON(data []byte) error {
	var wire struct {
		Rooms      []Room          `json:"rooms"`
		NextBatch  json.RawMessage `json:"next_batch"`
		TotalRooms int             `json:"total_rooms"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	token, err := decodeToken(wire.NextBatch)
	if err != nil {
		return fmt.Errorf("next_batch: %w", err)
	}
	p.Rooms, p.NextBatch, p.TotalRooms = wire.Rooms, token, wire.TotalRooms
	return nil
}

// MediaItem is one media entry for a server.
type MediaItem struct {
	MediaID            string `json:"media_id"`
	MediaType          string `json:"media_type"`
	MediaLength        int64  `json:"media_length"`
	CreatedTS          int64  `json:"created_ts"`
	LastAccessTS       int64  `json:"last_access_ts"`
	UploadName         string `json:"upload_name"`
	UserID             string `json:"user_id"`
	QuarantinedBy      string `json:"quarantined_by"`
	SafeFromQuarantine bool   `json:"safe_from_quarantine"`
	URLCache           bool   `json:"url_cache"`
	Authenticated      bool   `json:"authenticated"`
	SHA256             string `json:"sha256"`
}

// MediaPage is one page of media. NextToken is empty on the last page.
type MediaPage struct {
	LocalMedia  []MediaItem `json:"local_media"`
	RemoteMedia []MediaItem `json:"remote_media"`
	NextToken   string      `json:"next_token"`
	Total       int         `json:"total"`
}

// UnmarshalJSON accepts Synapse's pagination token as a JSON string or number.
func (p *MediaPage) UnmarshalJSON(data []byte) error {
	var wire struct {
		LocalMedia  []MediaItem     `json:"local_media"`
		RemoteMedia []MediaItem     `json:"remote_media"`
		NextToken   json.RawMessage `json:"next_token"`
		Total       int             `json:"total"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	token, err := decodeToken(wire.NextToken)
	if err != nil {
		return fmt.Errorf("next_token: %w", err)
	}
	p.LocalMedia, p.RemoteMedia, p.NextToken, p.Total = wire.LocalMedia, wire.RemoteMedia, token, wire.Total
	return nil
}

func decodeToken(raw json.RawMessage) (string, error) {
	value := strings.TrimSpace(string(raw))
	if value == "" || value == "null" {
		return "", nil
	}
	if value[0] == '"' {
		var token string
		if err := json.Unmarshal(raw, &token); err != nil {
			return "", err
		}
		return token, nil
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		return "", fmt.Errorf("expected a string or number, got %s", value)
	}
	return number.String(), nil
}
