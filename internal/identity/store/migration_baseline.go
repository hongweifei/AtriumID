package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// SchemaRequirement names one table (Column empty) or one column that a baseline version
// must have created.
type SchemaRequirement struct {
	Table  string
	Column string
}

// BaselinePlan is the deterministic schema expectation for baselining a pre-schema_migration
// database at one embedded migration version.
type BaselinePlan struct {
	Version  string
	Applied  []string
	Required []SchemaRequirement
	Future   []SchemaRequirement
}

// BaselineResult reports the versions recorded by MigrateBaseline.
type BaselineResult struct {
	Version        string
	Applied        []string
	CurrentVersion string
}

var (
	lineCommentPattern  = regexp.MustCompile(`(?m)--.*$`)
	blockCommentPattern = regexp.MustCompile(`(?s)/\*.*?\*/`)
	createTablePattern  = regexp.MustCompile(`(?i)CREATE\s+TABLE(?:\s+IF\s+NOT\s+EXISTS)?\s+([a-z_][a-z0-9_]*)`)
	alterTablePattern   = regexp.MustCompile(`(?is)ALTER\s+TABLE\s+([a-z_][a-z0-9_]*)\s+([^;]*);`)
	addColumnPattern    = regexp.MustCompile(`(?i)ADD\s+COLUMN\s+([a-z_][a-z0-9_]*)`)
)

// PlanMigrationBaseline derives the exact table/column expectations for version. It refuses
// unknown versions and never writes to the database.
func PlanMigrationBaseline(migrations fs.FS, version string) (BaselinePlan, error) {
	version = strings.TrimSpace(version)
	if version == "" {
		return BaselinePlan{}, errors.New("store: baseline requires an exact migration version")
	}
	names, _, err := migrationContents(migrations)
	if err != nil {
		return BaselinePlan{}, err
	}
	index := sort.SearchStrings(names, version)
	if index >= len(names) || names[index] != version {
		return BaselinePlan{}, fmt.Errorf("store: unknown migration version %q", version)
	}
	plan := BaselinePlan{Version: version}
	required := map[string]map[string]bool{}
	future := map[string]map[string]bool{}
	for _, name := range names {
		body, err := fs.ReadFile(migrations, name)
		if err != nil {
			return BaselinePlan{}, fmt.Errorf("store: read %s: %w", name, err)
		}
		requirements := parseSchemaRequirements(string(body))
		if name <= version {
			plan.Applied = append(plan.Applied, name)
			mergeRequirements(required, requirements)
		} else {
			mergeRequirements(future, requirements)
		}
	}
	// Core identity tables must exist regardless of which seed-only migration is chosen.
	for _, table := range []string{"app_tenant", "app_user"} {
		if _, ok := required[table]; !ok {
			required[table] = map[string]bool{}
		}
	}
	plan.Required = flattenRequirements(required)
	requiredTables := map[string]bool{}
	for _, requirement := range plan.Required {
		if requirement.Column == "" {
			requiredTables[requirement.Table] = true
		}
	}
	for _, requirement := range flattenRequirements(future) {
		// ALTER TABLE on a table introduced by an earlier migration is not a later table,
		// but its new columns are still checked for ambiguity.
		if requirement.Column == "" && requiredTables[requirement.Table] {
			continue
		}
		plan.Future = append(plan.Future, requirement)
	}
	return plan, nil
}

func parseSchemaRequirements(sql string) []SchemaRequirement {
	cleaned := blockCommentPattern.ReplaceAllString(sql, "")
	cleaned = lineCommentPattern.ReplaceAllString(cleaned, "")
	var requirements []SchemaRequirement
	for _, match := range createTablePattern.FindAllStringSubmatch(cleaned, -1) {
		requirements = append(requirements, SchemaRequirement{Table: match[1]})
	}
	for _, match := range alterTablePattern.FindAllStringSubmatch(cleaned, -1) {
		table := match[1]
		for _, column := range addColumnPattern.FindAllStringSubmatch(match[2], -1) {
			requirements = append(requirements, SchemaRequirement{Table: table, Column: column[1]})
		}
	}
	return requirements
}

func mergeRequirements(target map[string]map[string]bool, requirements []SchemaRequirement) {
	for _, requirement := range requirements {
		columns, ok := target[requirement.Table]
		if !ok {
			columns = map[string]bool{}
			target[requirement.Table] = columns
		}
		if requirement.Column != "" {
			columns[requirement.Column] = true
		}
	}
}

func flattenRequirements(source map[string]map[string]bool) []SchemaRequirement {
	tables := make([]string, 0, len(source))
	for table := range source {
		tables = append(tables, table)
	}
	sort.Strings(tables)
	var out []SchemaRequirement
	for _, table := range tables {
		out = append(out, SchemaRequirement{Table: table})
		columns := make([]string, 0, len(source[table]))
		for column := range source[table] {
			columns = append(columns, column)
		}
		sort.Strings(columns)
		for _, column := range columns {
			out = append(out, SchemaRequirement{Table: table, Column: column})
		}
	}
	return out
}

// schemaProbe abstracts the two catalog checks so baseline refusal logic is unit-testable.
type schemaProbe interface {
	TableExists(ctx context.Context, table string) (bool, error)
	ColumnExists(ctx context.Context, table, column string) (bool, error)
}

type pgSchemaProbe struct {
	tx pgx.Tx
}

func (p pgSchemaProbe) TableExists(ctx context.Context, table string) (bool, error) {
	var exists bool
	if err := p.tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
		return false, fmt.Errorf("store: inspect table %s: %w", table, err)
	}
	return exists, nil
}

func (p pgSchemaProbe) ColumnExists(ctx context.Context, table, column string) (bool, error) {
	var exists bool
	if err := p.tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2
		)`, table, column).Scan(&exists); err != nil {
		return false, fmt.Errorf("store: inspect column %s.%s: %w", table, column, err)
	}
	return exists, nil
}

// validateBaselinePlan refuses a database whose schema does not match the chosen version.
// Later tables/columns are ambiguity, not merely "already up to date".
func validateBaselinePlan(ctx context.Context, plan BaselinePlan, probe schemaProbe) error {
	for _, requirement := range plan.Required {
		if requirement.Column == "" {
			exists, err := probe.TableExists(ctx, requirement.Table)
			if err != nil {
				return err
			}
			if !exists {
				return fmt.Errorf("store: baseline %s requires missing table %s", plan.Version, requirement.Table)
			}
			continue
		}
		exists, err := probe.ColumnExists(ctx, requirement.Table, requirement.Column)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("store: baseline %s requires missing column %s.%s", plan.Version, requirement.Table, requirement.Column)
		}
	}
	for _, requirement := range plan.Future {
		var exists bool
		var err error
		if requirement.Column == "" {
			exists, err = probe.TableExists(ctx, requirement.Table)
		} else {
			exists, err = probe.ColumnExists(ctx, requirement.Table, requirement.Column)
		}
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		if requirement.Column == "" {
			return fmt.Errorf("store: baseline %s is ambiguous: table %s belongs to a later migration", plan.Version, requirement.Table)
		}
		return fmt.Errorf("store: baseline %s is ambiguous: column %s.%s belongs to a later migration", plan.Version, requirement.Table, requirement.Column)
	}
	return nil
}

// MigrateBaseline records applied migrations for a database created before
// schema_migration existed. It runs only when schema_migration is absent or empty, verifies
// every table/column introduced up to version and rejects any object from a later migration.
func (s *Store) MigrateBaseline(ctx context.Context, migrations fs.FS, version string) (BaselineResult, error) {
	plan, err := PlanMigrationBaseline(migrations, version)
	if err != nil {
		return BaselineResult{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BaselineResult{}, fmt.Errorf("store: begin baseline: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('atrium.migrations'))`); err != nil {
		return BaselineResult{}, fmt.Errorf("store: baseline lock: %w", err)
	}
	var initialized bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.schema_migration') IS NOT NULL`).Scan(&initialized); err != nil {
		return BaselineResult{}, fmt.Errorf("store: baseline state: %w", err)
	}
	if initialized {
		var rows int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM schema_migration`).Scan(&rows); err != nil {
			return BaselineResult{}, fmt.Errorf("store: baseline state: %w", err)
		}
		if rows > 0 {
			return BaselineResult{}, errors.New("store: schema_migration already contains versions; baseline is only for an empty history")
		}
	}
	if err := validateBaselinePlan(ctx, plan, pgSchemaProbe{tx: tx}); err != nil {
		return BaselineResult{}, err
	}
	_, checksums, err := migrationContents(migrations)
	if err != nil {
		return BaselineResult{}, err
	}
	if !initialized {
		if _, err := tx.Exec(ctx, `
			CREATE TABLE schema_migration (
				version text PRIMARY KEY,
				checksum text NOT NULL,
				applied_at timestamptz NOT NULL
			)`); err != nil {
			return BaselineResult{}, fmt.Errorf("store: migration table: %w", err)
		}
	}
	appliedAt := time.Now().UTC()
	for _, name := range plan.Applied {
		if _, err := tx.Exec(ctx,
			`INSERT INTO schema_migration (version, checksum, applied_at) VALUES ($1, $2, $3)`,
			name, checksums[name], appliedAt); err != nil {
			return BaselineResult{}, fmt.Errorf("store: record baseline %s: %w", name, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return BaselineResult{}, fmt.Errorf("store: commit baseline: %w", err)
	}
	if s.log != nil {
		s.log.InfoContext(ctx, "migration baseline recorded", "version", plan.Version, "migrations", len(plan.Applied))
	}
	return BaselineResult{Version: plan.Version, Applied: plan.Applied, CurrentVersion: plan.Version}, nil
}
