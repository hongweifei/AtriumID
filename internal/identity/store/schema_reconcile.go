package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/atrium-platform/atrium/internal/platform/schemadiff"
	"github.com/atrium-platform/atrium/schema"
)

// ErrSchemaConflict reports schema differences that cannot be applied without operator
// intervention. Automatic reconciliation never drops data or rebuilds tables.
var ErrSchemaConflict = errors.New("数据库结构存在需要人工处理的变更（不会自动执行破坏性操作）")

type schemaScript struct {
	script string
	parsed *schemadiff.Script
	hash   string
}

func loadSchemaScript(dialect database.Dialect) (*schemaScript, error) {
	script, err := schema.SQL(dialect)
	if err != nil {
		return nil, err
	}
	parsed, err := schemadiff.ParseScript(dialect, script)
	if err != nil {
		return nil, err
	}
	return &schemaScript{
		script: script,
		parsed: parsed,
		hash:   schemadiff.SchemaHash(script),
	}, nil
}

// EnsureSchema reconciles the actual database schema with the latest embedded schema.
// An empty database receives the full latest schema. A database whose schema_state hash
// matches returns immediately. A different schema is introspected and safe additive
// changes are applied in one transaction; destructive or ambiguous differences fail with
// the concrete operations that need operator action.
func (s *Store) EnsureSchema(ctx context.Context) error {
	info, err := loadSchemaScript(s.db.Dialect())
	if err != nil {
		return err
	}
	switch s.db.Dialect() {
	case database.DialectPostgres:
		return s.ensurePostgresSchema(ctx, info)
	case database.DialectLibSQL:
		return s.ensureLibSQLSchema(ctx, info)
	default:
		return fmt.Errorf("store: unsupported dialect %q", s.db.Dialect())
	}
}

// PlanSchema inspects the database and returns the reconciliation plan without applying
// it. It uses the same dialect write lock as EnsureSchema for a consistent diagnosis.
func (s *Store) PlanSchema(ctx context.Context) (*schemadiff.Plan, error) {
	info, err := loadSchemaScript(s.db.Dialect())
	if err != nil {
		return nil, err
	}
	switch s.db.Dialect() {
	case database.DialectPostgres:
		conn, err := s.db.Acquire(ctx)
		if err != nil {
			return nil, fmt.Errorf("store: acquire schema connection: %w", err)
		}
		defer conn.Close()
		if err := lockPostgresSchema(ctx, conn); err != nil {
			return nil, err
		}
		defer unlockPostgresSchema(conn)
		tx, err := conn.Begin(ctx)
		if err != nil {
			return nil, fmt.Errorf("store: begin schema plan: %w", err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		return s.planPostgresInTx(ctx, tx, info)
	case database.DialectLibSQL:
		conn, err := s.db.Acquire(ctx)
		if err != nil {
			return nil, fmt.Errorf("store: acquire schema connection: %w", err)
		}
		defer conn.Close()
		tx, err := conn.Begin(ctx)
		if err != nil {
			return nil, fmt.Errorf("store: acquire schema lock: %w", err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		return s.planLibSQLInTx(ctx, tx, info)
	default:
		return nil, fmt.Errorf("store: unsupported dialect %q", s.db.Dialect())
	}
}

func (s *Store) ensurePostgresSchema(ctx context.Context, info *schemaScript) error {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire schema connection: %w", err)
	}
	defer conn.Close()
	if err := lockPostgresSchema(ctx, conn); err != nil {
		return err
	}
	defer unlockPostgresSchema(conn)
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin schema reconciliation: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	plan, err := s.planPostgresInTx(ctx, tx, info)
	if err != nil {
		return err
	}
	if plan.UpToDate {
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("store: release schema lock: %w", err)
		}
		committed = true
		return nil
	}
	if plan.HasRequired() {
		return fmt.Errorf("%w\n%s", ErrSchemaConflict, plan.ConflictText())
	}
	if err := applyReconcilePlan(ctx, tx, plan, info); err != nil {
		return err
	}
	if err := updateSchemaMarker(ctx, tx, info.hash); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit schema reconciliation: %w", err)
	}
	committed = true
	s.logSchemaResult(ctx, plan)
	return nil
}

func (s *Store) ensureLibSQLSchema(ctx context.Context, info *schemaScript) error {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire schema connection: %w", err)
	}
	defer conn.Close()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire schema lock: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	plan, err := s.planLibSQLInTx(ctx, tx, info)
	if err != nil {
		return err
	}
	if plan.UpToDate {
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("store: release schema lock: %w", err)
		}
		committed = true
		return nil
	}
	if plan.HasRequired() {
		return fmt.Errorf("%w\n%s", ErrSchemaConflict, plan.ConflictText())
	}
	if err := applyReconcilePlan(ctx, tx, plan, info); err != nil {
		return err
	}
	if err := updateSchemaMarker(ctx, tx, info.hash); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit schema reconciliation: %w", err)
	}
	committed = true
	s.logSchemaResult(ctx, plan)
	return nil
}

func (s *Store) planPostgresInTx(ctx context.Context, tx database.Tx, info *schemaScript) (*schemadiff.Plan, error) {
	upToDate, err := schemaUpToDate(ctx, tx, database.DialectPostgres, info.hash)
	if err != nil {
		return nil, fmt.Errorf("store: inspect schema state: %w", err)
	}
	if upToDate {
		return &schemadiff.Plan{
			Dialect:    database.DialectPostgres,
			SchemaHash: info.hash,
			UpToDate:   true,
		}, nil
	}
	empty, err := isEmptySchema(ctx, tx, database.DialectPostgres)
	if err != nil {
		return nil, fmt.Errorf("store: inspect database tables: %w", err)
	}
	if empty {
		return &schemadiff.Plan{
			Dialect:    database.DialectPostgres,
			SchemaHash: info.hash,
			Initialize: true,
		}, nil
	}
	var actualSchema string
	if err := tx.QueryRow(ctx, `SELECT current_schema()`).Scan(&actualSchema); err != nil {
		return nil, fmt.Errorf("store: determine current schema: %w", err)
	}
	if strings.TrimSpace(actualSchema) == "" {
		return nil, fmt.Errorf("store: current PostgreSQL schema is empty")
	}
	desiredSchema := "atrium_desired_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	desired, err := schemadiff.BuildPostgresDesired(ctx, tx, desiredSchema, actualSchema, info.parsed)
	if err != nil {
		return nil, fmt.Errorf("store: build desired schema catalog: %w", err)
	}
	actual, err := schemadiff.InspectPostgres(ctx, tx, actualSchema)
	if err != nil {
		return nil, fmt.Errorf("store: inspect actual schema catalog: %w", err)
	}
	plan, err := schemadiff.PlanPostgres(desired, actual)
	if err != nil {
		return nil, fmt.Errorf("store: plan PostgreSQL schema: %w", err)
	}
	plan.SchemaHash = info.hash
	plan.Seeds = append([]string(nil), info.parsed.Data...)
	return plan, nil
}

func (s *Store) planLibSQLInTx(ctx context.Context, tx database.Tx, info *schemaScript) (*schemadiff.Plan, error) {
	upToDate, err := schemaUpToDate(ctx, tx, database.DialectLibSQL, info.hash)
	if err != nil {
		return nil, fmt.Errorf("store: inspect schema state: %w", err)
	}
	if upToDate {
		return &schemadiff.Plan{
			Dialect:    database.DialectLibSQL,
			SchemaHash: info.hash,
			UpToDate:   true,
		}, nil
	}
	empty, err := isEmptySchema(ctx, tx, database.DialectLibSQL)
	if err != nil {
		return nil, fmt.Errorf("store: inspect database tables: %w", err)
	}
	if empty {
		return &schemadiff.Plan{
			Dialect:    database.DialectLibSQL,
			SchemaHash: info.hash,
			Initialize: true,
		}, nil
	}
	desired, err := schemadiff.BuildSQLiteDesired(ctx, info.parsed)
	if err != nil {
		return nil, fmt.Errorf("store: build desired schema catalog: %w", err)
	}
	actual, err := schemadiff.InspectSQLiteForDesired(ctx, tx, desired)
	if err != nil {
		return nil, fmt.Errorf("store: inspect actual schema catalog: %w", err)
	}
	plan := schemadiff.PlanSQLite(desired, actual)
	plan.SchemaHash = info.hash
	plan.Seeds = append([]string(nil), info.parsed.Data...)
	return plan, nil
}

func schemaUpToDate(ctx context.Context, q database.Executor, dialect database.Dialect, desiredHash string) (bool, error) {
	switch dialect {
	case database.DialectPostgres:
		var tableExists bool
		if err := q.QueryRow(ctx, `SELECT to_regclass('schema_state') IS NOT NULL`).Scan(&tableExists); err != nil {
			return false, err
		}
		if !tableExists {
			return false, nil
		}
		var columnExists bool
		if err := q.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM information_schema.columns
			   WHERE table_schema = current_schema() AND table_name = 'schema_state' AND column_name = 'schema_hash')`).
			Scan(&columnExists); err != nil {
			return false, err
		}
		if !columnExists {
			return false, nil
		}
		var hash string
		err := q.QueryRow(ctx, `SELECT schema_hash FROM schema_state WHERE singleton = TRUE`).Scan(&hash)
		if errors.Is(err, database.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return hash == desiredHash, nil
	case database.DialectLibSQL:
		rows, err := q.Query(ctx, `PRAGMA table_info('schema_state')`)
		if err != nil {
			return false, err
		}
		hasHashColumn := false
		for rows.Next() {
			var (
				cid, notNull, pk int64
				name             string
				typ, dflt        *string
			)
			if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
				rows.Close()
				return false, err
			}
			if strings.EqualFold(name, "schema_hash") {
				hasHashColumn = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, err
		}
		rows.Close()
		if !hasHashColumn {
			return false, nil
		}
		var hash string
		err = q.QueryRow(ctx, `SELECT schema_hash FROM schema_state WHERE singleton = TRUE`).Scan(&hash)
		if errors.Is(err, database.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return hash == desiredHash, nil
	default:
		return false, fmt.Errorf("store: unsupported dialect %q", dialect)
	}
}

func isEmptySchema(ctx context.Context, q database.Executor, dialect database.Dialect) (bool, error) {
	var count int
	switch dialect {
	case database.DialectPostgres:
		if err := q.QueryRow(ctx,
			`SELECT count(*) FROM pg_class c
			   JOIN pg_namespace n ON n.oid = c.relnamespace
			  WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'p')`).Scan(&count); err != nil {
			return false, err
		}
	case database.DialectLibSQL:
		if err := q.QueryRow(ctx,
			`SELECT count(*) FROM sqlite_master
			  WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name NOT LIKE 'libsql_%'`).Scan(&count); err != nil {
			return false, err
		}
	default:
		return false, fmt.Errorf("store: unsupported dialect %q", dialect)
	}
	return count == 0, nil
}

func applyReconcilePlan(ctx context.Context, q database.Executor, plan *schemadiff.Plan, info *schemaScript) error {
	if plan.Initialize {
		for _, statement := range info.parsed.Statements {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err := q.Exec(ctx, statement); err != nil {
				return fmt.Errorf("store: initialize database schema: %w", err)
			}
		}
		return nil
	}
	for _, action := range plan.Actions {
		for _, statement := range action.Statements {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err := q.Exec(ctx, statement); err != nil {
				return fmt.Errorf("store: apply schema %s (%s): %w", action.Object, action.Kind, err)
			}
		}
	}
	for _, statement := range plan.Seeds {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := q.Exec(ctx, statement); err != nil {
			return fmt.Errorf("store: synchronize schema seed data: %w", err)
		}
	}
	return nil
}

func updateSchemaMarker(ctx context.Context, q database.Executor, hash string) error {
	var exists bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_state WHERE singleton = TRUE)`).Scan(&exists); err != nil {
		return fmt.Errorf("store: inspect schema_state marker: %w", err)
	}
	if exists {
		if _, err := q.Exec(ctx, `UPDATE schema_state SET schema_hash = $1 WHERE singleton = TRUE`, hash); err != nil {
			return fmt.Errorf("store: update schema_state marker: %w", err)
		}
		return nil
	}
	if _, err := q.Exec(ctx,
		`INSERT INTO schema_state (singleton, initialized_at, schema_hash) VALUES (TRUE, now(), $1)`, hash); err != nil {
		return fmt.Errorf("store: record schema_state marker: %w", err)
	}
	return nil
}

func (s *Store) logSchemaResult(ctx context.Context, plan *schemadiff.Plan) {
	if s.log == nil {
		return
	}
	if plan.Initialize {
		s.log.InfoContext(ctx, "database schema initialized")
		return
	}
	s.log.InfoContext(ctx, "database schema reconciled", "actions", len(plan.Actions), "seeds", len(plan.Seeds))
}

func lockPostgresSchema(ctx context.Context, conn database.Conn) error {
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext('atrium.schema'))`); err != nil {
		return fmt.Errorf("store: acquire schema lock: %w", err)
	}
	return nil
}

func unlockPostgresSchema(conn database.Conn) {
	unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtext('atrium.schema'))`); err != nil {
		_ = conn.Discard(unlockCtx)
	}
}
