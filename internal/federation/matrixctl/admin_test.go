package matrixctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func adminTestManager(t *testing.T, handler http.HandlerFunc) *Manager {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	dir := t.TempDir()
	manager, err := New(Config{
		DeployDir:     filepath.Join(dir, "matrix"),
		ControlScript: filepath.Join(dir, "matrix", "control.sh"),
		EnvFile:       filepath.Join(dir, "atrium.env"),
		AdminURL:      server.URL,
		AdminToken:    "admin-token",
		ServerName:    "example.org",
		Runner:        &fakeRunner{},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return manager
}

func TestUsersPagination(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s", r.Method)
		}
		if r.URL.Path != "/_synapse/admin/v2/users" {
			t.Errorf("path = %q", r.URL.Path)
		}
		query := r.URL.Query()
		if query.Get("from") != "100" || query.Get("limit") != "50" || query.Get("search_term") != "ali" {
			t.Errorf("query = %v", query)
		}
		if r.Header.Get("Authorization") != "Bearer admin-token" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		fmt.Fprint(w, `{"users":[{"name":"@alice:example.org","displayname":"Alice","avatar_url":"mxc://example.org/a","admin":true,"is_guest":false,"deactivated":false,"appservice_id":"atrium","user_type":"","creation_ts":1700000000000,"last_seen_ts":1700000001000}],"next_token":150,"total":2}`)
	})
	page, err := manager.Users(context.Background(), "ali", 100, 50)
	if err != nil {
		t.Fatalf("Users: %v", err)
	}
	if len(page.Users) != 1 {
		t.Fatalf("users = %+v", page.Users)
	}
	user := page.Users[0]
	if user.Name != "@alice:example.org" || user.DisplayName != "Alice" || !user.Admin || user.Guest || user.CreationTS != 1700000000000 {
		t.Fatalf("user = %+v", user)
	}
	if page.NextToken != "150" || page.Total != 2 {
		t.Fatalf("page = %+v", page)
	}
}

func TestUsersOmitsEmptySearch(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.URL.Query()["search_term"]; ok {
			t.Errorf("search_term should be omitted: %v", r.URL.Query())
		}
		if r.URL.Query().Get("limit") != "100" {
			t.Errorf("default limit missing: %v", r.URL.Query())
		}
		fmt.Fprint(w, `{"users":[],"total":0}`)
	})
	page, err := manager.Users(context.Background(), "", 0, 0)
	if err != nil {
		t.Fatalf("Users: %v", err)
	}
	if page.NextToken != "" || len(page.Users) != 0 {
		t.Fatalf("page = %+v", page)
	}
}

func TestDeactivateUserPayload(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if r.URL.Path != "/_synapse/admin/v1/deactivate/@alice:example.org" {
			t.Errorf("path = %q", r.URL.Path)
		}
		var body struct {
			Erase bool `json:"erase"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if !body.Erase {
			t.Errorf("erase = false")
		}
		fmt.Fprint(w, `{}`)
	})
	if err := manager.DeactivateUser(context.Background(), "@alice:example.org", true); err != nil {
		t.Fatalf("DeactivateUser: %v", err)
	}
}

func TestRooms(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_synapse/admin/v1/rooms" {
			t.Errorf("path = %q", r.URL.Path)
		}
		query := r.URL.Query()
		if query.Get("from") != "0" || query.Get("limit") != "25" || query.Get("search_term") != "team" {
			t.Errorf("query = %v", query)
		}
		fmt.Fprint(w, `{"rooms":[{"room_id":"!team:example.org","name":"Team","canonical_alias":"#team:example.org","joined_members":5,"joined_local_members":4,"version":"10","creator":"@alice:example.org","encryption":"m.megolm.v1.aes-sha2","federatable":true,"public":false,"join_rules":"invite","state_events":42}],"next_batch":25,"total_rooms":30}`)
	})
	page, err := manager.Rooms(context.Background(), "team", 0, 25)
	if err != nil {
		t.Fatalf("Rooms: %v", err)
	}
	if len(page.Rooms) != 1 {
		t.Fatalf("rooms = %+v", page.Rooms)
	}
	room := page.Rooms[0]
	if room.RoomID != "!team:example.org" || room.Name != "Team" || room.JoinedMembers != 5 || !room.Federatable || room.Encryption == "" {
		t.Fatalf("room = %+v", room)
	}
	if page.NextBatch != "25" || page.TotalRooms != 30 {
		t.Fatalf("page = %+v", page)
	}
}

func TestDeleteRoom(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("method = %s", r.Method)
		}
		if r.URL.Path != "/_synapse/admin/v1/rooms/!team:example.org" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.URL.Query().Get("block") != "true" || r.URL.Query().Get("purge") != "false" {
			t.Errorf("query = %v", r.URL.Query())
		}
		fmt.Fprint(w, `{"kicked_users":[],"failed_to_kick_users":[],"local_aliases":[]}`)
	})
	if err := manager.DeleteRoom(context.Background(), "!team:example.org", true, false); err != nil {
		t.Fatalf("DeleteRoom: %v", err)
	}
}

func TestMedia(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_synapse/admin/v1/media/example.org" {
			t.Errorf("path = %q", r.URL.Path)
		}
		query := r.URL.Query()
		if query.Get("from") != "10" || query.Get("limit") != "20" {
			t.Errorf("query = %v", query)
		}
		fmt.Fprint(w, `{"local_media":[{"media_id":"abc","media_type":"image/png","media_length":1234,"created_ts":1700000000000,"last_access_ts":1700000001000,"upload_name":"pic.png","user_id":"@alice:example.org","quarantined_by":"","safe_from_quarantine":true}],"next_token":"20","total":40}`)
	})
	page, err := manager.Media(context.Background(), "", 10, 20)
	if err != nil {
		t.Fatalf("Media: %v", err)
	}
	if len(page.LocalMedia) != 1 {
		t.Fatalf("media = %+v", page.LocalMedia)
	}
	item := page.LocalMedia[0]
	if item.MediaID != "abc" || item.MediaLength != 1234 || item.UploadName != "pic.png" || !item.SafeFromQuarantine {
		t.Fatalf("media item = %+v", item)
	}
	if page.NextToken != "20" || page.Total != 40 {
		t.Fatalf("page = %+v", page)
	}
}

func TestPurgeMediaCacheTimestamp(t *testing.T) {
	before := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if r.URL.Path != "/_synapse/admin/v1/purge_media_cache" {
			t.Errorf("path = %q", r.URL.Path)
		}
		want := strconv.FormatInt(before.UnixMilli(), 10)
		if got := r.URL.Query().Get("before_ts"); got != want {
			t.Errorf("before_ts = %q, want %q", got, want)
		}
		fmt.Fprint(w, `{"deleted":7}`)
	})
	deleted, err := manager.PurgeMediaCache(context.Background(), before)
	if err != nil {
		t.Fatalf("PurgeMediaCache: %v", err)
	}
	if deleted != 7 {
		t.Fatalf("deleted = %d", deleted)
	}
}

func TestServerVersion(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_synapse/admin/v1/server_version" {
			t.Errorf("path = %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"server_version":"1.121.0","python_version":"3.13.5"}`)
	})
	version, err := manager.ServerVersion(context.Background())
	if err != nil {
		t.Fatalf("ServerVersion: %v", err)
	}
	if version.ServerVersion != "1.121.0" || version.PythonVersion != "3.13.5" {
		t.Fatalf("version = %+v", version)
	}
}

func TestAdminHTTPError(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"errcode":"M_FORBIDDEN","error":"You are not a server admin"}`)
	})
	_, err := manager.Users(context.Background(), "", 0, 10)
	if err == nil {
		t.Fatal("expected an error")
	}
	var adminErr *AdminError
	if !errors.As(err, &adminErr) {
		t.Fatalf("error is not AdminError: %T %v", err, err)
	}
	if adminErr.StatusCode != http.StatusForbidden || adminErr.Code != "M_FORBIDDEN" || adminErr.Message != "You are not a server admin" {
		t.Fatalf("admin error = %+v", adminErr)
	}
	if !strings.Contains(adminErr.Body, "M_FORBIDDEN") {
		t.Fatalf("body = %q", adminErr.Body)
	}
	for _, want := range []string{"403", "M_FORBIDDEN", "You are not a server admin"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
}

func TestAdminNotConfigured(t *testing.T) {
	manager := testManager(t, &fakeRunner{})
	if manager.AdminEnabled() {
		t.Fatal("admin reported enabled without configuration")
	}
	if _, err := manager.Users(context.Background(), "", 0, 10); !errors.Is(err, ErrAdminNotConfigured) {
		t.Fatalf("Users error = %v", err)
	}
	if _, err := manager.ServerVersion(context.Background()); !errors.Is(err, ErrAdminNotConfigured) {
		t.Fatalf("ServerVersion error = %v", err)
	}
	if _, err := manager.Media(context.Background(), "", 0, 10); !errors.Is(err, ErrAdminNotConfigured) {
		t.Fatalf("Media error = %v", err)
	}
}

func TestAdminRejectsInvalidResponsesAndArguments(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `not json`)
	})
	if _, err := manager.ServerVersion(context.Background()); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Fatalf("invalid JSON error = %v", err)
	}

	unreachable := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	})
	if _, err := unreachable.Users(context.Background(), "", -1, 10); err == nil {
		t.Fatal("negative from accepted")
	}
	if _, err := unreachable.Users(context.Background(), "", 0, 501); err == nil {
		t.Fatal("oversized limit accepted")
	}
	if _, err := unreachable.Rooms(context.Background(), "", 0, -5); err == nil {
		t.Fatal("negative limit accepted")
	}
	if err := unreachable.DeactivateUser(context.Background(), "alice", false); err == nil {
		t.Fatal("invalid user ID accepted")
	}
	if err := unreachable.DeleteRoom(context.Background(), "team", false, true); err == nil {
		t.Fatal("invalid room ID accepted")
	}
	if _, err := unreachable.Media(context.Background(), "example.org/../x", 0, 10); err == nil {
		t.Fatal("invalid server name accepted")
	}
	if _, err := unreachable.PurgeMediaCache(context.Background(), time.Time{}); err == nil {
		t.Fatal("zero purge time accepted")
	}
}

func TestAdminEmptyBodyIsAnError(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	if _, err := manager.ServerVersion(context.Background()); err == nil || !strings.Contains(err.Error(), "empty response") {
		t.Fatalf("empty body error = %v", err)
	}
}

func TestPurgeMediaCacheRequiresCount(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{}`)
	})
	if _, err := manager.PurgeMediaCache(context.Background(), time.Now()); err == nil || !strings.Contains(err.Error(), "deleted") {
		t.Fatalf("missing count error = %v", err)
	}
}

func TestServerVersionRequiresVersion(t *testing.T) {
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{}`)
	})
	if _, err := manager.ServerVersion(context.Background()); err == nil || !strings.Contains(err.Error(), "server_version") {
		t.Fatalf("missing version error = %v", err)
	}
}

func TestAdminErrorBodyIsBounded(t *testing.T) {
	long := strings.Repeat("x", 2000)
	manager := adminTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, long)
	})
	_, err := manager.Users(context.Background(), "", 0, 10)
	var adminErr *AdminError
	if !errors.As(err, &adminErr) {
		t.Fatalf("error is not AdminError: %v", err)
	}
	if len([]rune(adminErr.Body)) > 257 {
		t.Fatalf("body not truncated: %d runes", len([]rune(adminErr.Body)))
	}
}
