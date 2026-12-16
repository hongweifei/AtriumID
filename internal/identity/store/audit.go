package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/platform/audit"
)

// ErrAuditRequiresTransaction reports a chain write outside its serialising transaction.
var ErrAuditRequiresTransaction = errors.New("store: audit append requires a transaction")

// AuditEntry is one structured audit record.
type AuditEntry struct {
	Seq        int64
	ID         uuid.UUID
	OccurredAt time.Time
	TenantID   *uuid.UUID
	ActorType  string
	ActorID    string
	Action     string
	TargetType string
	TargetID   string
	Outcome    string
	SourceIP   string
	RequestID  string
	Detail     json.RawMessage
	PrevHash   []byte
	Hash       []byte
}

func (e *AuditEntry) record() audit.Record {
	tenant := ""
	if e.TenantID != nil {
		tenant = e.TenantID.String()
	}
	return audit.Record{
		ID:         e.ID.String(),
		OccurredAt: e.OccurredAt,
		TenantID:   tenant,
		ActorType:  e.ActorType,
		ActorID:    e.ActorID,
		Action:     e.Action,
		TargetType: e.TargetType,
		TargetID:   e.TargetID,
		Outcome:    e.Outcome,
		SourceIP:   e.SourceIP,
		RequestID:  e.RequestID,
		Detail:     e.Detail,
	}
}

// AppendAudit extends the hash chain. It must run inside InTx so that the head lock and
// the insert form one serialised step.
func (s *Store) AppendAudit(ctx context.Context, entry *AuditEntry) error {
	if s.conn == nil {
		return ErrAuditRequiresTransaction
	}
	entry.OccurredAt = entry.OccurredAt.UTC().Truncate(time.Microsecond)
	var headSeq int64
	var prev []byte
	err := s.q().QueryRow(ctx, `SELECT seq, hash FROM audit_head WHERE singleton = TRUE FOR UPDATE`).Scan(&headSeq, &prev)
	switch {
	case errors.Is(err, database.ErrNoRows):
		prev = audit.GenesisHash[:]
	case err != nil:
		return fmt.Errorf("store: audit head: %w", err)
	}
	entry.PrevHash = prev
	detail := entry.Detail
	if len(detail) == 0 {
		detail = []byte("{}")
	}
	entry.Detail = detail
	entry.Hash = audit.Hash(prev, entry.record())
	err = s.q().QueryRow(ctx,
		`INSERT INTO audit_log (id, occurred_at, tenant_id, actor_type, actor_id, action, target_type, target_id,
		                        outcome, source_ip, request_id, detail, detail_canonical, prev_hash, hash)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,'')::inet,$11,$12,$13,$14,$15)
		 RETURNING seq`,
		entry.ID, entry.OccurredAt, entry.TenantID, entry.ActorType, entry.ActorID, entry.Action, entry.TargetType,
		entry.TargetID, entry.Outcome, entry.SourceIP, entry.RequestID, string(detail), string(detail), entry.PrevHash, entry.Hash).
		Scan(&entry.Seq)
	if err != nil {
		return fmt.Errorf("store: append audit: %w", err)
	}
	_, err = s.q().Exec(ctx,
		`INSERT INTO audit_head (singleton, seq, hash) VALUES (TRUE, $1, $2)
		 ON CONFLICT (singleton) DO UPDATE SET seq = EXCLUDED.seq, hash = EXCLUDED.hash`, entry.Seq, entry.Hash)
	if err != nil {
		return fmt.Errorf("store: advance audit head: %w", err)
	}
	return nil
}

// AuditFilter narrows an audit query.
type AuditFilter struct {
	TenantID     *uuid.UUID
	ActorID      string
	ActionPrefix string
	TargetID     string
	Outcome      string
	From         *time.Time
	To           *time.Time
	AfterSeq     int64
	Limit        int
}

// QueryAudit returns entries in ascending sequence order.
func (s *Store) QueryAudit(ctx context.Context, filter AuditFilter) ([]AuditEntry, error) {
	if filter.Limit <= 0 || filter.Limit > 1000 {
		filter.Limit = 200
	}
	rows, err := s.q().Query(ctx,
		`SELECT seq, id, occurred_at, tenant_id, actor_type, actor_id, action, target_type, target_id,
		        outcome, COALESCE(host(source_ip), ''), request_id, detail_canonical, prev_hash, hash
		   FROM audit_log
		  WHERE ($1::uuid IS NULL OR tenant_id = $1::uuid)
		    AND ($2::text = '' OR actor_id = $2)
		    AND ($3::text = '' OR action LIKE $3 || '%')
		    AND ($4::text = '' OR target_id = $4)
		    AND ($5::text = '' OR outcome = $5)
		    AND ($6::timestamptz IS NULL OR occurred_at >= $6)
		    AND ($7::timestamptz IS NULL OR occurred_at <= $7)
		    AND seq > $8
		  ORDER BY seq
		  LIMIT $9`,
		filter.TenantID, filter.ActorID, filter.ActionPrefix, filter.TargetID, filter.Outcome,
		filter.From, filter.To, filter.AfterSeq, filter.Limit)
	if err != nil {
		return nil, fmt.Errorf("store: query audit: %w", err)
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var detail string
		if err := rows.Scan(&e.Seq, &e.ID, &e.OccurredAt, &e.TenantID, &e.ActorType, &e.ActorID, &e.Action,
			&e.TargetType, &e.TargetID, &e.Outcome, &e.SourceIP, &e.RequestID, &detail, &e.PrevHash, &e.Hash); err != nil {
			return nil, err
		}
		e.Detail = json.RawMessage(detail)
		out = append(out, e)
	}
	return out, rows.Err()
}

// RecentAudit returns the newest matching entries, newest first. Dashboards and object
// pages summarise what just happened, so they must not read the start of the chain.
func (s *Store) RecentAudit(ctx context.Context, filter AuditFilter) ([]AuditEntry, error) {
	if filter.Limit <= 0 || filter.Limit > 1000 {
		filter.Limit = 50
	}
	actionPattern := escapeLike(filter.ActionPrefix) + "%"
	rows, err := s.q().Query(ctx,
		`SELECT seq, id, occurred_at, tenant_id, actor_type, actor_id, action, target_type, target_id,
		        outcome, COALESCE(host(source_ip), ''), request_id, detail_canonical, prev_hash, hash
		   FROM audit_log
		  WHERE ($1::uuid IS NULL OR tenant_id = $1::uuid)
		    AND ($2::text = '' OR actor_id = $2)
		    AND ($3::text = '' OR action LIKE $4 ESCAPE '\')
		    AND ($5::text = '' OR target_id = $5)
		    AND ($6::text = '' OR outcome = $6)
		    AND ($7::timestamptz IS NULL OR occurred_at >= $7)
		    AND ($8::timestamptz IS NULL OR occurred_at <= $8)
		    AND seq > $9
		  ORDER BY seq DESC
		  LIMIT $10`,
		filter.TenantID, filter.ActorID, filter.ActionPrefix, actionPattern, filter.TargetID,
		filter.Outcome, filter.From, filter.To, filter.AfterSeq, filter.Limit)
	if err != nil {
		return nil, fmt.Errorf("store: recent audit: %w", err)
	}
	defer rows.Close()
	out := make([]AuditEntry, 0, filter.Limit)
	for rows.Next() {
		var e AuditEntry
		var detail string
		if err := rows.Scan(&e.Seq, &e.ID, &e.OccurredAt, &e.TenantID, &e.ActorType, &e.ActorID, &e.Action,
			&e.TargetType, &e.TargetID, &e.Outcome, &e.SourceIP, &e.RequestID, &detail, &e.PrevHash, &e.Hash); err != nil {
			return nil, err
		}
		e.Detail = json.RawMessage(detail)
		out = append(out, e)
	}
	return out, rows.Err()
}

// QueryAuditPage applies the same filters as QueryAudit and returns one ascending
// sequence page together with the total number of matching entries. Action prefixes are
// matched literally so % and _ are not wildcards.
func (s *Store) QueryAuditPage(ctx context.Context, filter AuditFilter, limit, offset int) ([]AuditEntry, int, error) {
	filter.Outcome = normalizeListStatus(filter.Outcome, "success", "failure", "denied", "error")
	if limit < 0 {
		limit = 0
	}
	if offset < 0 {
		offset = 0
	}
	actionPattern := escapeLike(filter.ActionPrefix) + "%"
	where := `($1::uuid IS NULL OR tenant_id = $1::uuid)
		    AND ($2::text = '' OR actor_id = $2)
		    AND ($3::text = '' OR action LIKE $4 ESCAPE '\')
		    AND ($5::text = '' OR target_id = $5)
		    AND ($6::text = '' OR outcome = $6)
		    AND ($7::timestamptz IS NULL OR occurred_at >= $7)
		    AND ($8::timestamptz IS NULL OR occurred_at <= $8)
		    AND seq > $9`
	args := []any{filter.TenantID, filter.ActorID, filter.ActionPrefix, actionPattern,
		filter.TargetID, filter.Outcome, filter.From, filter.To, filter.AfterSeq}
	var total int
	if err := s.q().QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count audit: %w", err)
	}
	if limit == 0 {
		return []AuditEntry{}, total, nil
	}
	pageArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.q().Query(ctx,
		`SELECT seq, id, occurred_at, tenant_id, actor_type, actor_id, action, target_type, target_id,
		        outcome, COALESCE(host(source_ip), ''), request_id, detail_canonical, prev_hash, hash
		   FROM audit_log
		  WHERE `+where+`
		  ORDER BY seq
		  LIMIT $10 OFFSET $11`, pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: page audit: %w", err)
	}
	defer rows.Close()
	out := make([]AuditEntry, 0, limit)
	for rows.Next() {
		var e AuditEntry
		var detail string
		if err := rows.Scan(&e.Seq, &e.ID, &e.OccurredAt, &e.TenantID, &e.ActorType, &e.ActorID, &e.Action,
			&e.TargetType, &e.TargetID, &e.Outcome, &e.SourceIP, &e.RequestID, &detail, &e.PrevHash, &e.Hash); err != nil {
			return nil, 0, err
		}
		e.Detail = json.RawMessage(detail)
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// AuditWindow reads a contiguous chain segment for verification.
func (s *Store) AuditWindow(ctx context.Context, fromSeq, limit int64) ([]audit.Entry, error) {
	rows, err := s.q().Query(ctx,
		`SELECT seq, id, occurred_at, tenant_id, actor_type, actor_id, action, target_type, target_id,
		        outcome, COALESCE(host(source_ip), ''), request_id, detail_canonical, prev_hash, hash
		   FROM audit_log WHERE seq >= $1 ORDER BY seq LIMIT $2`, fromSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("store: audit window: %w", err)
	}
	defer rows.Close()
	var out []audit.Entry
	for rows.Next() {
		var e AuditEntry
		var detail string
		if err := rows.Scan(&e.Seq, &e.ID, &e.OccurredAt, &e.TenantID, &e.ActorType, &e.ActorID, &e.Action,
			&e.TargetType, &e.TargetID, &e.Outcome, &e.SourceIP, &e.RequestID, &detail, &e.PrevHash, &e.Hash); err != nil {
			return nil, err
		}
		e.Detail = json.RawMessage(detail)
		out = append(out, audit.Entry{Record: e.record(), Seq: e.Seq, PrevHash: e.PrevHash, Hash: e.Hash})
	}
	return out, rows.Err()
}

// AuditHashBefore returns the hash of the record immediately preceding seq.
func (s *Store) AuditHashBefore(ctx context.Context, seq int64) ([]byte, error) {
	var hash []byte
	err := s.q().QueryRow(ctx,
		`SELECT hash FROM audit_log WHERE seq < $1 ORDER BY seq DESC LIMIT 1`, seq).Scan(&hash)
	if err != nil {
		if errors.Is(err, database.ErrNoRows) {
			var anchor []byte
			anchorErr := s.q().QueryRow(ctx,
				`SELECT cutoff_hash FROM audit_prune_anchor WHERE singleton = TRUE`).Scan(&anchor)
			if anchorErr == nil {
				return anchor, nil
			}
			if errors.Is(anchorErr, database.ErrNoRows) {
				return nil, nil
			}
			return nil, fmt.Errorf("store: audit anchor: %w", anchorErr)
		}
		return nil, fmt.Errorf("store: audit predecessor: %w", err)
	}
	return hash, nil
}

// AuditPruneResult reports one retention pass.
type AuditPruneResult struct {
	Count      int64
	CutoffSeq  int64
	CutoffHash []byte
	PrunedAt   time.Time
}

// PruneAudit deletes entries older than the cutoff and stores the last removed hash so the
// remaining chain stays verifiable from its new first record.
func (s *Store) PruneAudit(ctx context.Context, before time.Time) (*AuditPruneResult, error) {
	result := &AuditPruneResult{PrunedAt: time.Now().UTC()}
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.beginAuditPrune(ctx); err != nil {
			return err
		}
		permit := true
		defer func() {
			if permit {
				_ = tx.endAuditPrune(context.WithoutCancel(ctx))
			}
		}()
		var cutoffSeq int64
		var cutoffHash []byte
		err := tx.q().QueryRow(ctx,
			`SELECT seq, hash FROM audit_log WHERE occurred_at < $1 ORDER BY seq DESC LIMIT 1`, before).
			Scan(&cutoffSeq, &cutoffHash)
		if errors.Is(err, database.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: audit retention cutoff: %w", err)
		}
		if _, err := tx.q().Exec(ctx,
			`INSERT INTO audit_prune_anchor (singleton, cutoff_seq, cutoff_hash, pruned_at)
			 VALUES (TRUE, $1, $2, $3)
			 ON CONFLICT (singleton) DO UPDATE
			 SET cutoff_seq = EXCLUDED.cutoff_seq, cutoff_hash = EXCLUDED.cutoff_hash, pruned_at = EXCLUDED.pruned_at`,
			cutoffSeq, cutoffHash, result.PrunedAt); err != nil {
			return fmt.Errorf("store: update audit anchor: %w", err)
		}
		tag, err := tx.q().Exec(ctx, `DELETE FROM audit_log WHERE seq <= $1`, cutoffSeq)
		if err != nil {
			return fmt.Errorf("store: prune audit: %w", err)
		}
		if err := tx.endAuditPrune(ctx); err != nil {
			return fmt.Errorf("store: clear audit prune permit: %w", err)
		}
		permit = false
		result.Count = tag.RowsAffected()
		result.CutoffSeq = cutoffSeq
		result.CutoffHash = cutoffHash
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) beginAuditPrune(ctx context.Context) error {
	switch s.db.Dialect() {
	case database.DialectPostgres:
		_, err := s.q().Exec(ctx, `SELECT set_config('atrium.audit_prune', 'on', true)`)
		return err
	case database.DialectLibSQL:
		_, err := s.q().Exec(ctx,
			`INSERT INTO audit_prune_permit (singleton) VALUES (1) ON CONFLICT (singleton) DO NOTHING`)
		return err
	default:
		return fmt.Errorf("store: unsupported dialect %q", s.db.Dialect())
	}
}

func (s *Store) endAuditPrune(ctx context.Context) error {
	if s.db.Dialect() != database.DialectLibSQL {
		return nil
	}
	_, err := s.q().Exec(ctx, `DELETE FROM audit_prune_permit WHERE singleton = 1`)
	return err
}
