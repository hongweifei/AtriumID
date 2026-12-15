// Package schemadiff builds the target catalog from the embedded latest schema and
// compares it with an existing database catalog. It only plans operations that
// preserve data; destructive or ambiguous changes are reported for operator action.
package schemadiff

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/atrium-platform/atrium/internal/platform/database"
)

// ActionKind identifies one automatically applicable schema operation.
type ActionKind string

const (
	ActionCreateFunction  ActionKind = "create_function"
	ActionReplaceFunction ActionKind = "replace_function"
	ActionCreateTable     ActionKind = "create_table"
	ActionAddColumn       ActionKind = "add_column"
	ActionCreateIndex     ActionKind = "create_index"
	ActionCreateTrigger   ActionKind = "create_trigger"
	ActionReplaceTrigger  ActionKind = "replace_trigger"
)

// Action is one automatic, data-preserving schema change. Statements are executed in
// order inside the reconciliation transaction.
type Action struct {
	Kind        ActionKind
	Object      string
	Table       string
	Description string
	Statements  []string
}

// Required describes an operation that would be destructive or ambiguous and must be
// performed explicitly by an operator.
type Required struct {
	Object    string
	Operation string
	Reason    string
}

// Plan is the complete result of comparing the latest schema with an existing database.
type Plan struct {
	Dialect    database.Dialect
	SchemaHash string
	UpToDate   bool
	// Initialize reports an empty database that must receive the complete latest schema.
	Initialize bool
	Actions    []Action
	Required   []Required
	Notes      []string
	// Seeds are idempotent seed statements executed after safe actions whenever the
	// recorded schema hash is stale.
	Seeds []string
}

// HasChanges reports whether the database needs any automatic work or marker update.
func (p *Plan) HasChanges() bool {
	return p.Initialize || !p.UpToDate && (len(p.Actions) > 0 || len(p.Seeds) > 0)
}

// HasRequired reports whether the plan contains operations requiring operator action.
func (p *Plan) HasRequired() bool { return len(p.Required) > 0 }

// ConflictText renders the concrete required operations as a multi-line message.
func (p *Plan) ConflictText() string {
	if len(p.Required) == 0 {
		return ""
	}
	lines := make([]string, 0, len(p.Required))
	for _, item := range p.Required {
		lines = append(lines, fmt.Sprintf("- %s：%s", item.Operation, item.Reason))
	}
	return strings.Join(lines, "\n")
}

// SchemaHash returns the stable fingerprint of the latest schema script. Line endings
// and surrounding whitespace are normalized so checkouts on Windows and Linux agree.
func SchemaHash(script string) string {
	normalized := strings.ReplaceAll(script, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	normalized = strings.TrimSpace(normalized) + "\n"
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// Catalog is one introspected database schema.
type Catalog struct {
	Tables    map[string]*Table
	NonTables map[string]string
	Indexes   map[string]*Index
	Triggers  map[string]*Trigger
	Functions map[string]*Function
}

func newCatalog() *Catalog {
	return &Catalog{
		Tables:    map[string]*Table{},
		NonTables: map[string]string{},
		Indexes:   map[string]*Index{},
		Triggers:  map[string]*Trigger{},
		Functions: map[string]*Function{},
	}
}

// Table is one base table in the catalog.
type Table struct {
	Name        string
	SQL         string
	Columns     map[string]*Column
	PrimaryKey  []string
	ForeignKeys []string
	Uniques     []string
	Checks      []string
	Constraints map[string]*Constraint
}

func newTable(name string) *Table {
	return &Table{
		Name:        name,
		Columns:     map[string]*Column{},
		Constraints: map[string]*Constraint{},
	}
}

// Column is one table column. Default is already normalized for comparison.
type Column struct {
	Name          string
	Type          string
	NotNull       bool
	HasDefault    bool
	Default       string
	Generated     bool
	GeneratedKind string
	GeneratedExpr string
	RawDefinition string
	HasPrimaryKey bool
	HasUnique     bool
	HasReferences bool
	HasCheck      bool
	Checks        []string
}

// Constraint is one PostgreSQL constraint; SQLite constraints are represented through
// the table PK/FK/unique/check fields instead.
type Constraint struct {
	Name       string
	Table      string
	Type       string
	Definition string
	Columns    []string
}

// Index is one explicit index.
type Index struct {
	Name       string
	Table      string
	SQL        string
	Definition string
}

// Trigger is one trigger.
type Trigger struct {
	Name       string
	Table      string
	SQL        string
	Definition string
}

// Function is one PostgreSQL function.
type Function struct {
	Name       string
	Key        string
	SQL        string
	Definition string
}

func lowerKey(value string) string { return strings.ToLower(strings.TrimSpace(value)) }

func tableKey(name string) string { return lowerKey(name) }

func triggerKey(table, name string) string { return lowerKey(table) + "\x00" + lowerKey(name) }

func constraintKey(table, kind, name string) string {
	return lowerKey(table) + "\x00" + lowerKey(kind) + "\x00" + lowerKey(name)
}

func sortActions(actions []Action) {
	order := map[ActionKind]int{
		ActionCreateTable:     1,
		ActionAddColumn:       2,
		ActionCreateIndex:     3,
		ActionCreateFunction:  4,
		ActionReplaceFunction: 5,
		ActionCreateTrigger:   6,
		ActionReplaceTrigger:  7,
	}
	sort.SliceStable(actions, func(i, j int) bool {
		return order[actions[i].Kind] < order[actions[j].Kind]
	})
}
