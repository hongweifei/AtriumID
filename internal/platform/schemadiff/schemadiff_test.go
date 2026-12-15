package schemadiff

import (
	"strings"
	"testing"
)

func TestSchemaHashNormalizesLineEndingsAndDetectsChanges(t *testing.T) {
	left := "CREATE TABLE a (id TEXT);\n"
	right := "\r\nCREATE TABLE a (id TEXT);\r\n"
	if SchemaHash(left) != SchemaHash(right) {
		t.Fatalf("hash differs on line endings: %s vs %s", SchemaHash(left), SchemaHash(right))
	}
	if SchemaHash(left) == SchemaHash("CREATE TABLE a (id TEXT, extra TEXT);") {
		t.Fatal("hash did not change when schema changed")
	}
	if len(SchemaHash(left)) != 64 {
		t.Fatalf("hash length = %d", len(SchemaHash(left)))
	}
}

func TestParseTableSQLGeneratedColumnsAndChecks(t *testing.T) {
	parsed, err := parseTableSQL(`CREATE TABLE "t" (
		id TEXT PRIMARY KEY,
		body TEXT,
		v TEXT GENERATED ALWAYS AS (lower(coalesce(body, ''))) STORED,
		note TEXT CHECK (note <> ''),
		CONSTRAINT t_check CHECK (id <> '')
	)`)
	if err != nil {
		t.Fatal(err)
	}
	v := parsed.Columns["v"]
	if v == nil || !v.Generated || v.GeneratedKind != "STORED" || v.GeneratedExpr != normalizeSQL("lower(coalesce(body, ''))") {
		t.Fatalf("generated column = %+v", v)
	}
	note := parsed.Columns["note"]
	if note == nil || !note.HasCheck || len(note.Checks) != 1 || note.Checks[0] != normalizeSQL("note <> ''") {
		t.Fatalf("note column = %+v", note)
	}
	id := parsed.Columns["id"]
	if id == nil || !id.HasPrimaryKey {
		t.Fatalf("id column = %+v", id)
	}
	if len(parsed.TableChecks) != 1 || parsed.TableChecks[0] != normalizeSQL("id <> ''") {
		t.Fatalf("table checks = %+v", parsed.TableChecks)
	}
}

func TestPlanSQLiteAdditiveChangedTriggerAndDestructive(t *testing.T) {
	widgetsDesired, widgetsActual := sqliteFixtureTables()
	desired := newCatalog()
	desired.Tables["widgets"] = widgetsDesired
	desired.Indexes["widgets_name_ix"] = &Index{
		Name: "widgets_name_ix", Table: "widgets",
		SQL:        "CREATE INDEX widgets_name_ix ON widgets (name)",
		Definition: normalizeSQL("CREATE INDEX widgets_name_ix ON widgets (name)"),
	}
	desired.Triggers[triggerKey("widgets", "widgets_guard")] = &Trigger{
		Name: "widgets_guard", Table: "widgets",
		SQL:        "CREATE TRIGGER widgets_guard AFTER INSERT ON widgets BEGIN SELECT 1; END",
		Definition: "new-definition",
	}
	actual := newCatalog()
	actual.Tables["widgets"] = widgetsActual
	actual.Tables["legacy_extra"] = newTable("legacy_extra")
	actual.Triggers[triggerKey("widgets", "widgets_guard")] = &Trigger{
		Name: "widgets_guard", Table: "widgets",
		SQL:        "CREATE TRIGGER widgets_guard AFTER INSERT ON widgets BEGIN SELECT 2; END",
		Definition: "old-definition",
	}

	plan := PlanSQLite(desired, actual)
	if plan.HasRequired() {
		t.Fatalf("safe plan has required ops: %+v", plan.Required)
	}
	kinds := map[ActionKind]int{}
	for _, action := range plan.Actions {
		kinds[action.Kind]++
		if action.Kind == ActionAddColumn && !strings.Contains(action.Statements[0], "ALTER TABLE \"widgets\" ADD COLUMN note TEXT NOT NULL DEFAULT ''") {
			t.Fatalf("add column statement = %q", action.Statements[0])
		}
	}
	for _, kind := range []ActionKind{ActionAddColumn, ActionCreateIndex, ActionReplaceTrigger} {
		if kinds[kind] != 1 {
			t.Fatalf("kind %s count = %d, actions=%+v", kind, kinds[kind], plan.Actions)
		}
	}
	if len(plan.Actions) != 3 {
		t.Fatalf("action count = %d, actions=%+v", len(plan.Actions), plan.Actions)
	}
	if !strings.Contains(strings.Join(plan.Notes, "\n"), "legacy_extra") {
		t.Fatalf("extra table note missing: %+v", plan.Notes)
	}

	// Adding a generated column or changing an existing column's type/nullability is
	// destructive/ambiguous for SQLite and must be reported, never applied.
	desiredGenerated := cloneSQLiteCatalog(desired)
	desiredGenerated.Tables["widgets"].Columns["search"] = &Column{
		Name: "search", Type: "TEXT", Generated: true, GeneratedKind: "STORED",
		GeneratedExpr: normalizeSQL("lower(name)"), RawDefinition: "search TEXT GENERATED ALWAYS AS (lower(name)) STORED",
	}
	plan = PlanSQLite(desiredGenerated, actual)
	if !plan.HasRequired() {
		t.Fatal("missing generated column was not reported as required")
	}
	foundGenerated := false
	for _, req := range plan.Required {
		if strings.Contains(req.Operation, "生成列") {
			foundGenerated = true
		}
	}
	if !foundGenerated {
		t.Fatalf("required operations = %+v", plan.Required)
	}

	desiredDestructive := cloneSQLiteCatalog(desired)
	actualDestructive := cloneSQLiteCatalog(actual)
	actualDestructive.Tables["widgets"].Columns["name"].Type = "INTEGER"
	actualDestructive.Tables["widgets"].Columns["legacy"] = &Column{
		Name: "legacy", Type: "TEXT", RawDefinition: "legacy TEXT",
	}
	plan = PlanSQLite(desiredDestructive, actualDestructive)
	if !plan.HasRequired() {
		t.Fatal("destructive differences were not reported")
	}
	joined := plan.ConflictText()
	for _, needle := range []string{"DROP COLUMN", "legacy", "类型不兼容"} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("conflict text missing %q: %s", needle, joined)
		}
	}
}

func TestPlanSQLiteTriggerChangeRecreate(t *testing.T) {
	desired := newCatalog()
	actual := newCatalog()
	trigger := "CREATE TRIGGER widgets_guard AFTER INSERT ON widgets BEGIN SELECT 1; END"
	desired.Triggers[triggerKey("widgets", "widgets_guard")] = &Trigger{
		Name: "widgets_guard", Table: "widgets", SQL: trigger, Definition: normalizeSQL(trigger),
	}
	oldTrigger := "CREATE TRIGGER widgets_guard AFTER INSERT ON widgets BEGIN SELECT 2; END"
	actual.Triggers[triggerKey("widgets", "widgets_guard")] = &Trigger{
		Name: "widgets_guard", Table: "widgets", SQL: oldTrigger, Definition: normalizeSQL(oldTrigger),
	}
	plan := PlanSQLite(desired, actual)
	if plan.HasRequired() || len(plan.Actions) != 1 || plan.Actions[0].Kind != ActionReplaceTrigger {
		t.Fatalf("trigger plan = %+v", plan)
	}
	if len(plan.Actions[0].Statements) != 2 || !strings.HasPrefix(plan.Actions[0].Statements[0], "DROP TRIGGER IF EXISTS") {
		t.Fatalf("trigger replacement statements = %+v", plan.Actions[0].Statements)
	}
}

func TestPlanPostgresAdditiveAndDestructive(t *testing.T) {
	desired := newCatalog()
	table := newTable("users")
	table.SQL = `CREATE TABLE users (
		id text PRIMARY KEY,
		name text,
		locale text CHECK (locale IS NULL OR locale = 'zh-CN')
	)`
	table.Columns["id"] = &Column{Name: "id", Type: "text", NotNull: true, HasPrimaryKey: true, RawDefinition: "id text PRIMARY KEY"}
	table.Columns["name"] = &Column{Name: "name", Type: "text", RawDefinition: "name text"}
	table.Columns["locale"] = &Column{
		Name: "locale", Type: "text", HasCheck: true,
		Checks:        []string{normalizeSQL("locale IS NULL OR locale = 'zh-CN'")},
		RawDefinition: "locale text CHECK (locale IS NULL OR locale = 'zh-CN')",
	}
	table.PrimaryKey = []string{"id"}
	localeConstraint := &Constraint{
		Name: "users_locale_check", Table: "users", Type: "check",
		Definition: normalizeSQL("CHECK (locale IS NULL OR locale = 'zh-CN')"),
		Columns:    []string{"locale"},
	}
	table.Constraints[constraintKey("users", "check", "users_locale_check")] = localeConstraint
	desired.Tables["users"] = table
	desired.Indexes["users_name_ix"] = &Index{
		Name: "users_name_ix", Table: "users",
		SQL:        "CREATE INDEX users_name_ix ON users (name)",
		Definition: normalizeSQL("CREATE INDEX users_name_ix ON users (name)"),
	}
	fnKey := "users_touch()"
	desired.Functions[fnKey] = &Function{
		Name: "users_touch", Key: fnKey,
		SQL:        "CREATE FUNCTION users_touch() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NEW; END;$$;",
		Definition: "desired-function",
	}
	desired.Triggers[triggerKey("users", "users_guard")] = &Trigger{
		Name: "users_guard", Table: "users",
		SQL:        `CREATE TRIGGER users_guard BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION users_touch();`,
		Definition: "desired-trigger",
	}

	actual := newCatalog()
	actualTable := newTable("users")
	actualTable.Columns["id"] = &Column{Name: "id", Type: "text", NotNull: true}
	actualTable.Columns["name"] = &Column{Name: "name", Type: "text"}
	actualTable.PrimaryKey = []string{"id"}
	actual.Tables["users"] = actualTable
	actual.Tables["legacy_extra"] = newTable("legacy_extra")
	actual.Functions[fnKey] = &Function{Name: "users_touch", Key: fnKey, Definition: "actual-function"}
	actual.Triggers[triggerKey("users", "users_guard")] = &Trigger{
		Name: "users_guard", Table: "users", Definition: "actual-trigger",
	}

	plan, err := PlanPostgres(desired, actual)
	if err != nil {
		t.Fatal(err)
	}
	if plan.HasRequired() {
		t.Fatalf("additive PostgreSQL plan has required ops: %+v", plan.Required)
	}
	counts := map[ActionKind]int{}
	for _, action := range plan.Actions {
		counts[action.Kind]++
		if action.Kind == ActionReplaceFunction && !strings.HasPrefix(strings.TrimSpace(action.Statements[0]), "CREATE OR REPLACE FUNCTION") {
			t.Fatalf("function replacement SQL = %q", action.Statements[0])
		}
	}
	for _, kind := range []ActionKind{ActionAddColumn, ActionCreateIndex, ActionReplaceFunction, ActionReplaceTrigger} {
		if counts[kind] != 1 {
			t.Fatalf("kind %s count = %d, actions=%+v", kind, counts[kind], plan.Actions)
		}
	}
	if !strings.Contains(strings.Join(plan.Notes, "\n"), "legacy_extra") {
		t.Fatalf("extra table note missing: %+v", plan.Notes)
	}

	destructiveActual := cloneCatalog(actual)
	destructiveActual.Tables["users"].Columns["legacy"] = &Column{
		Name: "legacy", Type: "text", RawDefinition: "legacy text",
	}
	destructiveActual.Tables["users"].Columns["name"].Type = "integer"
	table.Constraints[constraintKey("users", "unique", "users_id_unique")] = &Constraint{
		Name: "users_id_unique", Table: "users", Type: "unique",
		Definition: normalizeSQL("UNIQUE (id)"), Columns: []string{"id"},
	}
	plan, err = PlanPostgres(desired, destructiveActual)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.HasRequired() {
		t.Fatal("destructive PostgreSQL differences not reported")
	}
	text := plan.ConflictText()
	for _, needle := range []string{"DROP COLUMN", "legacy", "TYPE text", "ADD CONSTRAINT", "users_id_unique"} {
		if !strings.Contains(text, needle) {
			t.Fatalf("conflict text missing %q:\n%s", needle, text)
		}
	}
}

func sqliteFixtureTables() (*Table, *Table) {
	desired := newTable("widgets")
	desired.SQL = "CREATE TABLE widgets (id TEXT PRIMARY KEY, name TEXT NOT NULL, note TEXT NOT NULL DEFAULT '')"
	desired.Columns["id"] = &Column{Name: "id", Type: "TEXT", HasPrimaryKey: true, RawDefinition: "id TEXT PRIMARY KEY"}
	desired.Columns["name"] = &Column{Name: "name", Type: "TEXT", NotNull: true, RawDefinition: "name TEXT NOT NULL"}
	desired.Columns["note"] = &Column{
		Name: "note", Type: "TEXT", NotNull: true, HasDefault: true,
		Default: normalizeDefault("''"), RawDefinition: "note TEXT NOT NULL DEFAULT ''",
	}
	desired.PrimaryKey = []string{"id"}

	actual := newTable("widgets")
	actual.SQL = "CREATE TABLE widgets (id TEXT PRIMARY KEY, name TEXT NOT NULL)"
	actual.Columns["id"] = &Column{Name: "id", Type: "TEXT", HasPrimaryKey: true, RawDefinition: "id TEXT PRIMARY KEY"}
	actual.Columns["name"] = &Column{Name: "name", Type: "TEXT", NotNull: true, RawDefinition: "name TEXT NOT NULL"}
	actual.PrimaryKey = []string{"id"}
	return desired, actual
}

func cloneSQLiteCatalog(source *Catalog) *Catalog {
	out := newCatalog()
	for key, table := range source.Tables {
		copied := newTable(table.Name)
		copied.SQL = table.SQL
		copied.PrimaryKey = append([]string(nil), table.PrimaryKey...)
		copied.ForeignKeys = append([]string(nil), table.ForeignKeys...)
		copied.Uniques = append([]string(nil), table.Uniques...)
		copied.Checks = append([]string(nil), table.Checks...)
		for name, column := range table.Columns {
			value := *column
			value.Checks = append([]string(nil), column.Checks...)
			copied.Columns[name] = &value
		}
		out.Tables[key] = copied
	}
	for key, index := range source.Indexes {
		value := *index
		out.Indexes[key] = &value
	}
	for key, trigger := range source.Triggers {
		value := *trigger
		out.Triggers[key] = &value
	}
	for key, function := range source.Functions {
		value := *function
		out.Functions[key] = &value
	}
	return out
}

func cloneCatalog(source *Catalog) *Catalog {
	out := cloneSQLiteCatalog(source)
	for key, table := range source.Tables {
		for constraintKeyValue, constraint := range table.Constraints {
			value := *constraint
			value.Columns = append([]string(nil), constraint.Columns...)
			out.Tables[key].Constraints[constraintKeyValue] = &value
		}
	}
	for key, value := range source.NonTables {
		out.NonTables[key] = value
	}
	return out
}
