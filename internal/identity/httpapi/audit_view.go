package httpapi

import (
	"context"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

// auditRow is the console's presentation model for one audit entry: the stored record
// plus the operator name and a jump target resolved in one place, so every audit view
// looks the same and never prints raw identifiers.
type auditRow struct {
	store.AuditEntry
	Actor      string
	TargetName string
	TargetURL  string
}

// auditRows decorates entries with operator names and object links. Unknown actor kinds
// fall back to the recorded identifier, which is the account name for self-service
// actions.
func (s *Server) auditRows(ctx context.Context, tenantID uuid.UUID, entries []store.AuditEntry) ([]auditRow, error) {
	actorIDs := make([]uuid.UUID, 0, len(entries))
	seen := make(map[uuid.UUID]bool, len(entries))
	for _, entry := range entries {
		if entry.ActorType != "user" && entry.ActorType != "service" {
			continue
		}
		parsed, err := uuid.Parse(entry.ActorID)
		if err != nil || seen[parsed] {
			continue
		}
		seen[parsed] = true
		actorIDs = append(actorIDs, parsed)
	}
	users, err := s.st.UsersByIDs(ctx, tenantID, actorIDs)
	if err != nil {
		return nil, err
	}
	rows := make([]auditRow, 0, len(entries))
	for _, entry := range entries {
		row := auditRow{AuditEntry: entry}
		switch entry.ActorType {
		case "user", "service":
			if actorID, err := uuid.Parse(entry.ActorID); err == nil {
				if user, ok := users[actorID]; ok {
					row.Actor = user.Username
				}
			}
			if row.Actor == "" {
				row.Actor = entry.ActorType
			}
		case "anonymous":
			row.Actor = entry.ActorID
		default:
			row.Actor = entry.ActorType
		}
		row.TargetName, row.TargetURL = auditTarget(entry)
		rows = append(rows, row)
	}
	return rows, nil
}

// auditTarget names the object an entry acted on and, where the console has a page for
// it, links there.
func auditTarget(entry store.AuditEntry) (string, string) {
	if entry.TargetID == "" {
		return "", ""
	}
	switch entry.TargetType {
	case "user":
		if targetID, err := uuid.Parse(entry.TargetID); err == nil {
			return "用户", "/console/users/" + targetID.String()
		}
		return "用户", ""
	case "client":
		return "OIDC 客户端", "/console/clients/" + entry.TargetID
	case "role", "role_binding":
		return "角色", ""
	case "session":
		return "会话", ""
	case "space":
		return "协作空间", ""
	default:
		return entry.TargetType, ""
	}
}
