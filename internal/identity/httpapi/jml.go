package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

// The signed JML surface accepts one JSON document per event:
//
//	{
//	  "event_id": "hr-2026-000123",          // required, globally unique
//	  "event_type": "joiner|mover|leaver",   // required
//	  "occurred_at": "2026-12-13T08:00:00Z", // required, RFC3339
//	  "tenant": "acme",                      // required, tenant slug
//	  "user": {
//	    "id": "uuid",                        // mover/leaver: optional identifier
//	    "username": "alice",                 // joiner: required; mover/leaver: identifier
//	    "email": "alice@acme.test",          // joiner: required; mover/leaver: identifier
//	    "display_name": "Alice",             // joiner: optional, defaults to username
//	    "locale": "zh-CN"                    // optional account language
//	  },
//	  "org_units": ["engineering"],          // joiner: memberships; mover: exact set
//	  "groups": ["staff"],                   // joiner: memberships; mover: exact set
//	  "primary_org_unit": "engineering",     // optional, must be in org_units
//	  "reason": "left the company"           // optional, recorded on leave
//	}
//
// Requests carry X-Atrium-JML-Timestamp (Unix seconds or RFC3339) and
// X-Atrium-JML-Signature = hex(HMAC-SHA256(secret, timestamp + "\n" + body)).
// Timestamps outside ATRIUM_JML_REPLAY_WINDOW are rejected.
const (
	jmlTimestampHeader = "X-Atrium-JML-Timestamp"
	jmlSignatureHeader = "X-Atrium-JML-Signature"
	maxJMLBodyBytes    = 1 << 20
)

type jmlUser struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Locale      string `json:"locale"`
}

type jmlRequest struct {
	EventID        string    `json:"event_id"`
	EventType      string    `json:"event_type"`
	OccurredAt     time.Time `json:"occurred_at"`
	Tenant         string    `json:"tenant"`
	User           jmlUser   `json:"user"`
	OrgUnits       []string  `json:"org_units"`
	Groups         []string  `json:"groups"`
	PrimaryOrgUnit string    `json:"primary_org_unit"`
	Reason         string    `json:"reason"`
}

// signJML computes the wire signature for a body.
func signJML(secret string, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte{'\n'})
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// verifyJMLSignature compares a submitted signature with the expected one.
func verifyJMLSignature(secret, timestamp string, body []byte, submitted string) bool {
	expected := signJML(secret, timestamp, body)
	got, err := hex.DecodeString(strings.TrimSpace(submitted))
	if err != nil {
		return false
	}
	want, err := hex.DecodeString(expected)
	if err != nil {
		return false
	}
	return hmac.Equal(want, got)
}

// parseJMLTimestamp accepts Unix seconds and RFC3339 timestamps.
func parseJMLTimestamp(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, errors.New("missing timestamp")
	}
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.Unix(seconds, 0).UTC(), nil
	}
	value, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, err
	}
	return value.UTC(), nil
}

// jmlTimestampFresh enforces the replay window in both directions.
func jmlTimestampFresh(now, timestamp time.Time, window time.Duration) bool {
	delta := now.Sub(timestamp)
	return delta <= window && delta >= -window
}

func (s *Server) auditJML(r *http.Request, tenantID *uuid.UUID, eventID, outcome string, detail any) {
	result := "success"
	if outcome == "rejected" {
		result = "denied"
	}
	err := s.st.InTx(r.Context(), func(tx *store.Store) error {
		return s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: tenantID, ActorType: "service", ActorID: "jml",
			Action: "jml.event." + outcome, TargetType: "jml_event", TargetID: eventID,
			Outcome: result, Detail: detail,
		})
	})
	if err != nil {
		s.log.ErrorContext(r.Context(), "audit jml event", "error", err)
	}
}

// jmlIngest accepts a signed Joiner/Mover/Leaver event from an HR or IdP system.
// It is mounted at POST /jml/events with HMAC authentication only; it is deliberately
// outside the admin token surface, so HR does not need an administrative credential.
func (s *Server) jmlIngest(w http.ResponseWriter, r *http.Request) {
	if s.cfg.JMLSecret == "" {
		platform.WriteProblem(w, r, http.StatusServiceUnavailable, "jml_disabled", "JML 入站未启用")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJMLBodyBytes+1))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "无法读取请求正文")
		return
	}
	if len(body) > maxJMLBodyBytes {
		platform.WriteProblem(w, r, http.StatusRequestEntityTooLarge, "invalid_request", "请求正文过大")
		return
	}
	timestampHeader := strings.TrimSpace(r.Header.Get(jmlTimestampHeader))
	timestamp, err := parseJMLTimestamp(timestampHeader)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusUnauthorized, "jml_unauthorized", "JML 时间戳缺失、无效或超出重放窗口")
		return
	}
	if !verifyJMLSignature(s.cfg.JMLSecret, timestampHeader, body, r.Header.Get(jmlSignatureHeader)) {
		platform.WriteProblem(w, r, http.StatusUnauthorized, "jml_unauthorized", "JML 签名校验失败")
		return
	}
	if !jmlTimestampFresh(s.now().UTC(), timestamp, s.cfg.JMLReplayWindow) {
		s.auditJML(r, nil, "", "rejected", map[string]any{"reason": "timestamp"})
		platform.WriteProblem(w, r, http.StatusUnauthorized, "jml_unauthorized", "JML 时间戳缺失、无效或超出重放窗口")
		return
	}
	var request jmlRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		s.auditJML(r, nil, "", "rejected", map[string]any{"reason": "body"})
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "JML 请求正文不是有效的事件对象")
		return
	}
	request.EventID = strings.TrimSpace(request.EventID)
	request.Tenant = strings.TrimSpace(request.Tenant)
	request.EventType = strings.TrimSpace(request.EventType)
	request.User.Username = strings.TrimSpace(request.User.Username)
	request.User.Email = strings.TrimSpace(request.User.Email)
	request.User.DisplayName = strings.TrimSpace(request.User.DisplayName)
	request.User.Locale = strings.TrimSpace(request.User.Locale)
	request.User.ID = strings.TrimSpace(request.User.ID)
	request.PrimaryOrgUnit = strings.TrimSpace(request.PrimaryOrgUnit)
	request.Reason = strings.TrimSpace(request.Reason)

	if detail := validateJMLRequest(&request, s.i18n.Bundle.Supports); detail != "" {
		s.auditJML(r, nil, request.EventID, "rejected", map[string]any{"reason": detail})
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", detail)
		return
	}
	ctx := r.Context()
	tenant, err := s.st.TenantBySlug(ctx, request.Tenant)
	if err != nil {
		outcome := "rejected"
		detail := map[string]any{"reason": "tenant", "tenant": request.Tenant}
		if err == store.ErrNotFound {
			s.auditJML(r, nil, request.EventID, outcome, detail)
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "租户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	tenantID := tenant.ID

	var units []*store.OrgUnit
	for _, key := range request.OrgUnits {
		unit, err := s.st.OrgUnitByKey(ctx, tenantID, strings.TrimSpace(key))
		if err != nil {
			s.auditJML(r, &tenantID, request.EventID, "rejected", map[string]any{"reason": "org_unit", "key": key})
			platform.WriteProblemf(w, r, http.StatusBadRequest, "invalid_request", "组织单元不存在: %s", key)
			return
		}
		units = append(units, unit)
	}
	var groups []*store.Group
	for _, key := range request.Groups {
		group, err := s.st.GroupByKey(ctx, tenantID, strings.TrimSpace(key))
		if err != nil {
			s.auditJML(r, &tenantID, request.EventID, "rejected", map[string]any{"reason": "group", "key": key})
			platform.WriteProblemf(w, r, http.StatusBadRequest, "invalid_request", "用户组不存在: %s", key)
			return
		}
		groups = append(groups, group)
	}
	var primary uuid.UUID
	if request.PrimaryOrgUnit != "" {
		found := false
		for _, unit := range units {
			if unit.Key == request.PrimaryOrgUnit {
				primary = unit.ID
				found = true
			}
		}
		if !found {
			s.auditJML(r, &tenantID, request.EventID, "rejected", map[string]any{"reason": "primary_org_unit"})
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "primary_org_unit 必须是 org_units 中的一项")
			return
		}
	} else if len(units) > 0 {
		primary = units[0].ID
	}

	now := s.now().UTC()
	var target *store.User
	if request.EventType == "joiner" {
		attributes := []string{request.User.Username, request.User.Email, request.User.DisplayName}
		password, err := auth.GeneratePassword(s.passwordPolicy(), attributes)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		hash, err := auth.HashPassword(password)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		target = &store.User{
			ID: id.New(), TenantID: tenantID, Username: request.User.Username,
			Email: request.User.Email, DisplayName: request.User.DisplayName,
			Locale: request.User.Locale, Status: "active", PasswordHash: hash,
			PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		}
	} else {
		target, err = s.jmlResolveUser(ctx, tenantID, request.User)
		if err != nil {
			if err == store.ErrNotFound {
				s.auditJML(r, &tenantID, request.EventID, "rejected", map[string]any{"reason": "user"})
				platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
				return
			}
			platform.InternalError(w, r, s.log, err)
			return
		}
	}

	var revoked []uuid.UUID
	var duplicate bool
	var previous *store.JMLEvent
	result, err := json.Marshal(map[string]any{
		"status": "accepted", "event_id": request.EventID, "event_type": request.EventType, "user_id": target.ID,
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	event := &store.JMLEvent{
		EventID: request.EventID, TenantID: tenantID, EventType: request.EventType,
		OccurredAt: request.OccurredAt.UTC(), ReceivedAt: now, UserID: &target.ID,
		Payload: body, Result: result,
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		fresh, err := tx.RecordJMLEvent(ctx, event)
		if err != nil {
			return err
		}
		if !fresh {
			previous, err = tx.JMLEventByID(ctx, request.EventID)
			if err != nil {
				return err
			}
			duplicate = true
			if previous.TenantID != tenantID || previous.EventType != request.EventType {
				return errJMLConflict
			}
			return s.appendAudit(ctx, tx, r, auditInput{
				TenantID: &previous.TenantID, ActorType: "service", ActorID: "jml",
				Action: "jml.event.duplicate", TargetType: "jml_event", TargetID: request.EventID,
				Outcome: "success", Detail: map[string]any{"event_type": previous.EventType},
			})
		}
		switch request.EventType {
		case "joiner":
			if err := s.jmlCreateJoiner(ctx, tx, tenantID, target, units, groups, now); err != nil {
				return err
			}
		case "mover":
			if request.User.Locale != "" {
				if err := tx.UpdateUserLocale(ctx, target.ID, request.User.Locale, now); err != nil {
					return err
				}
			}
			if err := tx.ReplaceMemberships(ctx, target.ID, jmlUnitIDs(units), primary, now); err != nil {
				return err
			}
			if err := tx.ReplaceGroupMembers(ctx, target.ID, jmlGroupIDs(groups), now); err != nil {
				return err
			}
			if err := s.publish(tx, events.KindUserMoved, events.AggregateUser, target.ID, &tenantID, events.UserMoved{
				UserID: target.ID, TenantID: tenantID, OrgUnits: jmlUnitIDs(units), Primary: primary,
			}); err != nil {
				return err
			}
		case "leaver":
			if err := tx.SetUserStatus(ctx, target.ID, "disabled", now, nil); err != nil {
				return err
			}
			revoked, err = tx.RevokeUserSessions(ctx, tenantID, target.ID, "jml_leaver", now)
			if err != nil {
				return err
			}
			if err := tx.RevokeRefreshByUser(ctx, tenantID, target.ID, "jml_leaver", now); err != nil {
				return err
			}
			if err := s.publish(tx, events.KindUserDisabled, events.AggregateUser, target.ID, &tenantID, events.UserLifecycle{
				UserID: target.ID, TenantID: tenantID, OccurredAt: request.OccurredAt.UTC(), Reason: request.Reason,
			}); err != nil {
				return err
			}
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &tenantID, ActorType: "service", ActorID: "jml",
			Action: "jml.event.accepted", TargetType: "jml_event", TargetID: request.EventID,
			Outcome: "success", Detail: map[string]any{
				"event_type": request.EventType, "user_id": target.ID.String(),
				"revoked_sessions": len(revoked),
			},
		})
	})
	if err != nil {
		if err == errJMLConflict {
			s.auditJML(r, &tenantID, request.EventID, "rejected", map[string]any{"reason": "conflict"})
			platform.WriteProblem(w, r, http.StatusConflict, "conflict", "event_id 已用于其他类型的事件")
			return
		}
		if store.IsUniqueViolation(err) {
			s.auditJML(r, &tenantID, request.EventID, "rejected", map[string]any{"reason": "duplicate_user"})
			platform.WriteProblem(w, r, http.StatusConflict, "conflict", "账号或邮箱已存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if duplicate {
		payload := map[string]any{"event_id": request.EventID, "status": "duplicate"}
		if previous != nil && len(previous.Result) > 0 {
			payload["result"] = json.RawMessage(previous.Result)
		}
		platform.WriteJSON(w, http.StatusOK, payload)
		return
	}
	if request.EventType == "leaver" {
		for _, sessionID := range revoked {
			if session, err := s.st.SessionByID(ctx, sessionID); err == nil {
				s.dispatchBackchannelLogout(ctx, session)
			}
		}
	}
	platform.WriteJSON(w, http.StatusCreated, map[string]any{
		"event_id": request.EventID, "status": "accepted",
		"event_type": request.EventType, "user_id": target.ID,
		"revoked_sessions": len(revoked),
	})
}

var errJMLConflict = errors.New("server: jml event identifier reused")

// jmlCreateJoiner writes the joiner side effects: the account, its memberships and the
// same tenant-scoped member binding used by other user-creation paths. It runs inside
// the caller's transaction so a failure leaves no partial account.
func (s *Server) jmlCreateJoiner(ctx context.Context, tx *store.Store, tenantID uuid.UUID, target *store.User, units []*store.OrgUnit, groups []*store.Group, now time.Time) error {
	if err := tx.CreateUser(ctx, target); err != nil {
		return err
	}
	for index, unit := range units {
		if err := tx.AddMembership(ctx, target.ID, unit.ID, index == 0, now); err != nil {
			return err
		}
	}
	for _, group := range groups {
		if _, err := tx.AddGroupMember(ctx, group.ID, target.ID, now); err != nil {
			return err
		}
	}
	role, err := tx.RoleByKey(ctx, tenantID, "member")
	if err != nil {
		return err
	}
	if err := tx.CreateBinding(ctx, &store.Binding{
		ID: id.New(), TenantID: tenantID, RoleID: role.ID, RoleKey: role.Key,
		SubjectKind: "user", SubjectID: target.ID, ScopeKind: policy.ScopeTenant, CreatedAt: now,
	}); err != nil {
		return err
	}
	return s.publish(tx, events.KindUserCreated, events.AggregateUser, target.ID, &tenantID, events.UserCreated{
		UserID: target.ID, TenantID: tenantID, Username: target.Username,
		Email: target.Email, DisplayName: target.DisplayName,
		OrgUnits: jmlUnitIDs(units), Groups: jmlGroupIDs(groups),
	})
}

// validateJMLRequest enforces the required fields of the documented schema.
func validateJMLRequest(request *jmlRequest, supports func(string) bool) string {
	if request.EventID == "" || len(request.EventID) > 128 {
		return "event_id 不能为空且不能超过 128 个字符"
	}
	switch request.EventType {
	case "joiner", "mover", "leaver":
	default:
		return "event_type 必须是 joiner、mover 或 leaver"
	}
	if request.OccurredAt.IsZero() {
		return "occurred_at 不能为空"
	}
	if request.Tenant == "" || len(request.Tenant) > 64 {
		return "tenant 不能为空且不能超过 64 个字符"
	}
	if request.User.Username == "" && request.User.ID == "" && request.User.Email == "" {
		return "user.username、user.id 或 user.email 至少填写一项"
	}
	if len(request.User.Username) > 255 || len(request.User.Email) > 320 {
		return "user 标识过长"
	}
	if request.User.ID != "" {
		if _, err := uuid.Parse(request.User.ID); err != nil {
			return "user.id 格式不正确"
		}
	}
	if request.User.Email != "" {
		if _, err := mail.ParseAddress(request.User.Email); err != nil {
			return "user.email 格式不正确"
		}
	}
	if request.User.Locale != "" && !supports(request.User.Locale) {
		return "user.locale 不受支持"
	}
	if request.EventType == "joiner" {
		if request.User.Username == "" || request.User.Email == "" {
			return "joiner 事件必须提供 user.username 与 user.email"
		}
		if request.User.DisplayName == "" {
			request.User.DisplayName = request.User.Username
		}
		if len(request.User.DisplayName) > 200 {
			return "user.display_name 不能超过 200 个字符"
		}
	}
	return ""
}

// jmlResolveUser resolves the mover/leaver target by id, username, then email.
func (s *Server) jmlResolveUser(ctx context.Context, tenantID uuid.UUID, spec jmlUser) (*store.User, error) {
	if spec.ID != "" {
		userID, err := uuid.Parse(spec.ID)
		if err != nil {
			return nil, store.ErrNotFound
		}
		user, err := s.st.UserByID(ctx, userID)
		if err != nil {
			return nil, err
		}
		if user.TenantID != tenantID {
			return nil, store.ErrNotFound
		}
		return user, nil
	}
	if spec.Username != "" {
		return s.st.UserByUsername(ctx, tenantID, spec.Username)
	}
	return s.st.UserByEmail(ctx, tenantID, spec.Email)
}

func jmlUnitIDs(units []*store.OrgUnit) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(units))
	for _, unit := range units {
		out = append(out, unit.ID)
	}
	return out
}

func jmlGroupIDs(groups []*store.Group) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(groups))
	for _, group := range groups {
		out = append(out, group.ID)
	}
	return out
}
