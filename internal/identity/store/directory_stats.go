package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// DirectoryMember is one account listed under a directory subject such as an
// organisation unit or a membership group.
type DirectoryMember struct {
	UserID   uuid.UUID
	Username string
}

// DirectoryMemberSet is a bounded member preview of one directory subject together
// with the subject's complete member count, so the directory page can show names and
// totals without loading every membership.
type DirectoryMemberSet struct {
	Members []DirectoryMember
	Total   int
}

// OrgUnitMembers resolves a bounded member preview and the total member count for each
// organisation node of a tenant in one query, ordered by account name.
func (s *Store) OrgUnitMembers(ctx context.Context, tenantID uuid.UUID, unitIDs []uuid.UUID, limit int) (map[uuid.UUID]DirectoryMemberSet, error) {
	out := make(map[uuid.UUID]DirectoryMemberSet, len(unitIDs))
	if len(unitIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(unitIDs)+2)
	args = append(args, tenantID, limit)
	placeholders := make([]string, 0, len(unitIDs))
	for _, unitID := range unitIDs {
		args = append(args, unitID)
		placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
	}
	rows, err := s.q().Query(ctx,
		`SELECT subject_id, user_id, username, total
		   FROM (
		     SELECT m.org_unit_id AS subject_id, u.id AS user_id, u.username,
		            count(*) OVER (PARTITION BY m.org_unit_id) AS total,
		            row_number() OVER (PARTITION BY m.org_unit_id ORDER BY u.username, u.id) AS row_order
		       FROM membership m
		       JOIN org_unit o ON o.id = m.org_unit_id
		       JOIN app_user u ON u.id = m.user_id
		      WHERE o.tenant_id = $1 AND u.tenant_id = $1
		        AND m.org_unit_id IN (`+strings.Join(placeholders, ",")+`)
		   ) ranked
		  WHERE row_order <= $2
		  ORDER BY subject_id, row_order`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: org unit members: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var subjectID uuid.UUID
		var total int
		var member DirectoryMember
		if err := rows.Scan(&subjectID, &member.UserID, &member.Username, &total); err != nil {
			return nil, err
		}
		set := out[subjectID]
		set.Total = total
		set.Members = append(set.Members, member)
		out[subjectID] = set
	}
	return out, rows.Err()
}

// GroupMembers resolves a bounded member preview and the total member count for each
// membership group of a tenant in one query, ordered by account name.
func (s *Store) GroupMembers(ctx context.Context, tenantID uuid.UUID, groupIDs []uuid.UUID, limit int) (map[uuid.UUID]DirectoryMemberSet, error) {
	out := make(map[uuid.UUID]DirectoryMemberSet, len(groupIDs))
	if len(groupIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(groupIDs)+2)
	args = append(args, tenantID, limit)
	placeholders := make([]string, 0, len(groupIDs))
	for _, groupID := range groupIDs {
		args = append(args, groupID)
		placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
	}
	rows, err := s.q().Query(ctx,
		`SELECT subject_id, user_id, username, total
		   FROM (
		     SELECT gm.group_id AS subject_id, u.id AS user_id, u.username,
		            count(*) OVER (PARTITION BY gm.group_id) AS total,
		            row_number() OVER (PARTITION BY gm.group_id ORDER BY u.username, u.id) AS row_order
		       FROM group_member gm
		       JOIN user_group g ON g.id = gm.group_id
		       JOIN app_user u ON u.id = gm.user_id
		      WHERE g.tenant_id = $1 AND u.tenant_id = $1
		        AND gm.group_id IN (`+strings.Join(placeholders, ",")+`)
		   ) ranked
		  WHERE row_order <= $2
		  ORDER BY subject_id, row_order`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: group members: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var subjectID uuid.UUID
		var total int
		var member DirectoryMember
		if err := rows.Scan(&subjectID, &member.UserID, &member.Username, &total); err != nil {
			return nil, err
		}
		set := out[subjectID]
		set.Total = total
		set.Members = append(set.Members, member)
		out[subjectID] = set
	}
	return out, rows.Err()
}
