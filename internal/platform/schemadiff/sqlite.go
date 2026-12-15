package schemadiff

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/atrium-platform/atrium/internal/platform/database"
)

// BuildSQLiteDesired executes the latest libSQL schema into an in-memory database and
// introspects the resulting catalog. The latest schema file remains the only source.
func BuildSQLiteDesired(ctx context.Context, script *Script) (*Catalog, error) {
	cfg := database.Config{
		URL:       ":memory:",
		Dialect:   database.DialectLibSQL,
		LocalPath: ":memory:",
	}
	db, err := database.Open(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("schemadiff: open desired libSQL database: %w", err)
	}
	defer db.Close()
	for _, statement := range script.Statements {
		if _, err := db.Exec(ctx, statement); err != nil {
			return nil, fmt.Errorf("schemadiff: execute desired schema statement: %w", err)
		}
	}
	return InspectSQLite(ctx, db)
}

// InspectSQLite introspects the SQLite catalog of q.
func InspectSQLite(ctx context.Context, q database.Executor) (*Catalog, error) {
	return inspectSQLite(ctx, q, nil)
}

// InspectSQLiteForDesired introspects only tables present in desired in detail.
// Unrelated existing tables are retained as name-only entries so unusual DDL in tables
// outside Atrium's schema cannot block reconciliation; they are reported as notes.
func InspectSQLiteForDesired(ctx context.Context, q database.Executor, desired *Catalog) (*Catalog, error) {
	return inspectSQLite(ctx, q, desired)
}

func inspectSQLite(ctx context.Context, q database.Executor, desired *Catalog) (*Catalog, error) {
	cat := newCatalog()
	rows, err := q.Query(ctx,
		`SELECT name, type FROM sqlite_master
		  WHERE type IN ('table', 'view')
		    AND name NOT LIKE 'sqlite_%'
		    AND name NOT LIKE 'libsql_%'
		  ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("schemadiff: list SQLite tables: %w", err)
	}
	type relation struct{ name, kind string }
	var relations []relation
	for rows.Next() {
		var item relation
		if err := rows.Scan(&item.name, &item.kind); err != nil {
			rows.Close()
			return nil, err
		}
		relations = append(relations, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, rel := range relations {
		if rel.kind != "table" {
			cat.NonTables[lowerKey(rel.name)] = rel.kind
			continue
		}
		key := tableKey(rel.name)
		if desired != nil {
			if _, wanted := desired.Tables[key]; !wanted {
				cat.Tables[key] = newTable(rel.name)
				continue
			}
		}
		table, err := inspectSQLiteTable(ctx, q, rel.name)
		if err != nil {
			return nil, err
		}
		cat.Tables[tableKey(table.Name)] = table
	}
	if err := inspectSQLiteIndexes(ctx, q, cat); err != nil {
		return nil, err
	}
	if err := inspectSQLiteTriggers(ctx, q, cat); err != nil {
		return nil, err
	}
	return cat, nil
}

func inspectSQLiteTable(ctx context.Context, q database.Executor, tableName string) (*Table, error) {
	var tableSQL string
	if err := q.QueryRow(ctx,
		`SELECT COALESCE(sql, '') FROM sqlite_master WHERE type = 'table' AND name = $1`,
		tableName).Scan(&tableSQL); err != nil {
		return nil, fmt.Errorf("schemadiff: read table %s: %w", tableName, err)
	}
	parsed, err := parseTableSQL(tableSQL)
	if err != nil {
		return nil, schemaParseError("parse SQLite table "+tableName, err)
	}
	table := newTable(tableName)
	table.SQL = tableSQL
	table.Checks = append(table.Checks, parsed.TableChecks...)
	sortStringsInPlace(table.Checks)

	rows, err := q.Query(ctx, `PRAGMA table_xinfo(`+quoteSQLiteLiteral(tableName)+`)`)
	if err != nil {
		return nil, fmt.Errorf("schemadiff: inspect columns of %s: %w", tableName, err)
	}
	type pkEntry struct {
		order int64
		name  string
	}
	var pkEntries []pkEntry
	for rows.Next() {
		var (
			cid, notNull, pk, hidden int64
			name                     string
			typ, dflt                *string
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk, &hidden); err != nil {
			rows.Close()
			return nil, fmt.Errorf("schemadiff: scan column of %s: %w", tableName, err)
		}
		if hidden == 1 {
			continue
		}
		column := &Column{
			Name:    name,
			Type:    normalizeType(pointerValue(typ)),
			NotNull: notNull != 0,
		}
		if dflt != nil {
			column.HasDefault = true
			column.Default = normalizeDefault(*dflt)
		}
		key := lowerKey(name)
		if parsedColumn, ok := parsed.Columns[key]; ok {
			column.RawDefinition = parsedColumn.RawDefinition
			column.Checks = parsedColumn.Checks
			column.HasCheck = parsedColumn.HasCheck
			column.HasPrimaryKey = parsedColumn.HasPrimaryKey
			column.HasUnique = parsedColumn.HasUnique
			column.HasReferences = parsedColumn.HasReferences
			if parsedColumn.Generated {
				column.Generated = true
				column.GeneratedExpr = parsedColumn.GeneratedExpr
				column.GeneratedKind = parsedColumn.GeneratedKind
			}
		}
		if hidden == 2 || hidden == 3 {
			column.Generated = true
			if hidden == 3 {
				column.GeneratedKind = "STORED"
			} else if column.GeneratedKind == "" {
				column.GeneratedKind = "VIRTUAL"
			}
			if column.GeneratedExpr == "" {
				rows.Close()
				return nil, fmt.Errorf("schemadiff: cannot parse generated expression for %s.%s", tableName, name)
			}
		}
		table.Columns[key] = column
		if pk > 0 {
			pkEntries = append(pkEntries, pkEntry{order: pk, name: key})
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	sort.Slice(pkEntries, func(i, j int) bool { return pkEntries[i].order < pkEntries[j].order })
	for _, item := range pkEntries {
		table.PrimaryKey = append(table.PrimaryKey, item.name)
	}
	if err := inspectSQLiteForeignKeys(ctx, q, table); err != nil {
		return nil, err
	}
	if err := inspectSQLiteUniqueConstraints(ctx, q, table); err != nil {
		return nil, err
	}
	return table, nil
}

func inspectSQLiteForeignKeys(ctx context.Context, q database.Executor, table *Table) error {
	rows, err := q.Query(ctx, `PRAGMA foreign_key_list(`+quoteSQLiteLiteral(table.Name)+`)`)
	if err != nil {
		return fmt.Errorf("schemadiff: inspect foreign keys of %s: %w", table.Name, err)
	}
	type fkGroup struct {
		table, onUpdate, onDelete, match string
		from, to                         []string
	}
	groups := map[int64]*fkGroup{}
	var ids []int64
	for rows.Next() {
		var (
			id, seq                               int64
			targetTable, from, onUpdate, onDelete string
			match                                 string
			to                                    *string
		)
		if err := rows.Scan(&id, &seq, &targetTable, &from, &to, &onUpdate, &onDelete, &match); err != nil {
			rows.Close()
			return fmt.Errorf("schemadiff: scan foreign key of %s: %w", table.Name, err)
		}
		group, ok := groups[id]
		if !ok {
			group = &fkGroup{
				table:    lowerKey(targetTable),
				onUpdate: strings.ToUpper(strings.TrimSpace(onUpdate)),
				onDelete: strings.ToUpper(strings.TrimSpace(onDelete)),
				match:    strings.ToUpper(strings.TrimSpace(match)),
			}
			groups[id] = group
			ids = append(ids, id)
		}
		group.from = append(group.from, lowerKey(from))
		group.to = append(group.to, lowerKey(pointerValue(to)))
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		group := groups[id]
		table.ForeignKeys = append(table.ForeignKeys,
			fmt.Sprintf("(%s)->%s(%s) on_update=%s on_delete=%s match=%s",
				strings.Join(group.from, ","), group.table, strings.Join(group.to, ","),
				group.onUpdate, group.onDelete, group.match))
	}
	return nil
}

func inspectSQLiteUniqueConstraints(ctx context.Context, q database.Executor, table *Table) error {
	rows, err := q.Query(ctx, `PRAGMA index_list(`+quoteSQLiteLiteral(table.Name)+`)`)
	if err != nil {
		return fmt.Errorf("schemadiff: list indexes of %s: %w", table.Name, err)
	}
	type indexEntry struct {
		name   string
		origin string
	}
	var entries []indexEntry
	for rows.Next() {
		var (
			seq, unique, partial int64
			name                 string
			origin               *string
		)
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			rows.Close()
			return fmt.Errorf("schemadiff: scan index list of %s: %w", table.Name, err)
		}
		entries = append(entries, indexEntry{name: name, origin: pointerValue(origin)})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.origin != "u" {
			continue
		}
		columns, err := sqliteIndexColumns(ctx, q, entry.name)
		if err != nil {
			return fmt.Errorf("schemadiff: unique constraint of %s: %w", table.Name, err)
		}
		table.Uniques = append(table.Uniques, strings.Join(columns, ","))
	}
	sortStringsInPlace(table.Uniques)
	return nil
}

func sqliteIndexColumns(ctx context.Context, q database.Executor, indexName string) ([]string, error) {
	rows, err := q.Query(ctx, `PRAGMA index_info(`+quoteSQLiteLiteral(indexName)+`)`)
	if err != nil {
		return nil, err
	}
	type entry struct {
		seq  int64
		name string
	}
	var items []entry
	for rows.Next() {
		var (
			seqno, cid int64
			name       *string
		)
		if err := rows.Scan(&seqno, &cid, &name); err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, entry{seq: seqno, name: lowerKey(pointerValue(name))})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	sort.Slice(items, func(i, j int) bool { return items[i].seq < items[j].seq })
	columns := make([]string, 0, len(items))
	for _, item := range items {
		columns = append(columns, item.name)
	}
	return columns, nil
}

func inspectSQLiteIndexes(ctx context.Context, q database.Executor, cat *Catalog) error {
	rows, err := q.Query(ctx,
		`SELECT name, tbl_name, COALESCE(sql, '')
		   FROM sqlite_master
		  WHERE type = 'index' AND sql IS NOT NULL AND name NOT LIKE 'sqlite_%'
		  ORDER BY name`)
	if err != nil {
		return fmt.Errorf("schemadiff: list SQLite indexes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, table, sql string
		if err := rows.Scan(&name, &table, &sql); err != nil {
			return err
		}
		cat.Indexes[lowerKey(name)] = &Index{
			Name:       name,
			Table:      table,
			SQL:        ensureSemicolon(sql),
			Definition: normalizeSQL(sql),
		}
	}
	return rows.Err()
}

func inspectSQLiteTriggers(ctx context.Context, q database.Executor, cat *Catalog) error {
	rows, err := q.Query(ctx,
		`SELECT name, tbl_name, COALESCE(sql, '')
		   FROM sqlite_master
		  WHERE type = 'trigger' AND sql IS NOT NULL AND name NOT LIKE 'sqlite_%'
		  ORDER BY name`)
	if err != nil {
		return fmt.Errorf("schemadiff: list SQLite triggers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, table, sql string
		if err := rows.Scan(&name, &table, &sql); err != nil {
			return err
		}
		cat.Triggers[triggerKey(table, name)] = &Trigger{
			Name:       name,
			Table:      table,
			SQL:        ensureSemicolon(sql),
			Definition: normalizeSQL(sql),
		}
	}
	return rows.Err()
}

// PlanSQLite compares desired and actual SQLite catalogs and returns the plan.
func PlanSQLite(desired, actual *Catalog) *Plan {
	plan := &Plan{Dialect: database.DialectLibSQL}
	var actions []Action
	var required []Required

	for _, tableKeyValue := range orderedDesiredTables(desired, actual) {
		desiredTable := desired.Tables[tableKeyValue]
		if kind, ok := actual.NonTables[tableKeyValue]; ok {
			required = append(required, Required{
				Object:    desiredTable.Name,
				Operation: `处理同名对象 ` + quoteIdent(desiredTable.Name) + `（` + kind + `）并重建为表`,
				Reason:    "最新结构要求该对象是表，现有对象类型不同，必须由操作人员转换",
			})
			continue
		}
		actualTable, exists := actual.Tables[tableKeyValue]
		if !exists {
			actions = append(actions, Action{
				Kind:        ActionCreateTable,
				Object:      desiredTable.Name,
				Table:       desiredTable.Name,
				Description: "创建缺失的表 " + desiredTable.Name,
				Statements:  []string{ensureSemicolon(desiredTable.SQL)},
			})
			continue
		}
		tableActions, tableRequired := planSQLiteTable(desiredTable, actualTable)
		actions = append(actions, tableActions...)
		required = append(required, tableRequired...)
	}
	for _, tableKeyValue := range sortedTableNames(actual) {
		if _, ok := desired.Tables[tableKeyValue]; !ok {
			plan.Notes = append(plan.Notes, "保留现有额外表 "+actual.Tables[tableKeyValue].Name+"，不自动删除")
		}
	}

	// Explicit indexes.
	for _, key := range sortedIndexNames(desired) {
		desiredIndex := desired.Indexes[key]
		if _, ok := desired.Tables[tableKey(desiredIndex.Table)]; !ok {
			return planWith(plan, actions, required, Required{
				Object: desiredIndex.Name, Operation: "无法定位索引 " + desiredIndex.Name + " 所属表",
				Reason: "最新结构索引引用的表缺失",
			})
		}
		actualIndex, exists := actual.Indexes[key]
		if !exists {
			actions = append(actions, Action{
				Kind:        ActionCreateIndex,
				Object:      desiredIndex.Name,
				Table:       desiredIndex.Table,
				Description: "创建缺失的索引 " + desiredIndex.Name,
				Statements:  []string{ensureSemicolon(desiredIndex.SQL)},
			})
			continue
		}
		if actualIndex.Definition != desiredIndex.Definition {
			required = append(required, Required{
				Object:    desiredIndex.Name,
				Operation: `DROP INDEX ` + quoteIdent(actualIndex.Name) + `; ` + strings.TrimSpace(desiredIndex.SQL),
				Reason:    "索引定义与最新结构不同，需要操作人员确认后重建",
			})
		}
	}
	for _, key := range sortedIndexNames(actual) {
		actualIndex := actual.Indexes[key]
		if _, ok := desired.Indexes[key]; ok {
			continue
		}
		if _, desiredTable := desired.Tables[tableKey(actualIndex.Table)]; !desiredTable {
			continue
		}
		required = append(required, Required{
			Object:    actualIndex.Name,
			Operation: `DROP INDEX ` + quoteIdent(actualIndex.Name),
			Reason:    "索引不在最新结构中，需要操作人员确认后删除",
		})
	}

	// Triggers.
	for _, key := range sortedTriggerKeys(desired) {
		desiredTrigger := desired.Triggers[key]
		actualTrigger, exists := actual.Triggers[key]
		if !exists {
			actions = append(actions, Action{
				Kind:        ActionCreateTrigger,
				Object:      desiredTrigger.Name,
				Table:       desiredTrigger.Table,
				Description: "创建缺失的触发器 " + desiredTrigger.Name,
				Statements:  []string{ensureSemicolon(desiredTrigger.SQL)},
			})
			continue
		}
		if actualTrigger.Definition != desiredTrigger.Definition {
			actions = append(actions, Action{
				Kind:        ActionReplaceTrigger,
				Object:      desiredTrigger.Name,
				Table:       desiredTrigger.Table,
				Description: "重建定义已变化的触发器 " + desiredTrigger.Name,
				Statements: []string{
					`DROP TRIGGER IF EXISTS ` + quoteIdent(actualTrigger.Name),
					ensureSemicolon(desiredTrigger.SQL),
				},
			})
		}
	}
	for _, key := range sortedTriggerKeys(actual) {
		actualTrigger := actual.Triggers[key]
		if _, ok := desired.Triggers[key]; ok {
			continue
		}
		if _, desiredTable := desired.Tables[tableKey(actualTrigger.Table)]; !desiredTable {
			continue
		}
		required = append(required, Required{
			Object:    actualTrigger.Table + "." + actualTrigger.Name,
			Operation: `DROP TRIGGER IF EXISTS ` + quoteIdent(actualTrigger.Name),
			Reason:    "触发器不在最新结构中，可能改变业务数据，需要操作人员确认后删除",
		})
	}
	return planWith(plan, actions, required)
}

func planSQLiteTable(desiredTable, actualTable *Table) ([]Action, []Required) {
	var actions []Action
	var required []Required

	for _, columnKey := range sortedColumnNames(desiredTable) {
		desiredColumn := desiredTable.Columns[columnKey]
		actualColumn, exists := actualTable.Columns[columnKey]
		if !exists {
			switch {
			case desiredColumn.Generated:
				required = append(required, Required{
					Object:    desiredTable.Name + "." + desiredColumn.Name,
					Operation: `重建表 ` + quoteIdent(desiredTable.Name) + ` 以添加生成列 ` + quoteIdent(desiredColumn.Name),
					Reason:    "SQLite 无法通过 ALTER TABLE 添加生成列，必须重建表",
				})
			case desiredColumn.HasPrimaryKey || desiredColumn.HasUnique || desiredColumn.HasReferences || containsColumn(desiredTable.PrimaryKey, columnKey):
				required = append(required, Required{
					Object:    desiredTable.Name + "." + desiredColumn.Name,
					Operation: `重建表 ` + quoteIdent(desiredTable.Name) + ` 以添加列 ` + quoteIdent(desiredColumn.Name),
					Reason:    "新增列带有主键、唯一或外键约束，SQLite 需要重建表",
				})
			case desiredColumn.NotNull && !desiredColumn.HasDefault:
				required = append(required, Required{
					Object:    desiredTable.Name + "." + desiredColumn.Name,
					Operation: `重建表 ` + quoteIdent(desiredTable.Name) + ` 以添加非空列 ` + quoteIdent(desiredColumn.Name),
					Reason:    "新增列没有默认值且要求非空，现有数据无法满足，需要重新建表或先回填数据",
				})
			case desiredColumn.HasDefault && !sqliteConstantDefault(desiredColumn.Default):
				required = append(required, Required{
					Object:    desiredTable.Name + "." + desiredColumn.Name,
					Operation: `重建表 ` + quoteIdent(desiredTable.Name) + ` 以添加带表达式默认值的列 ` + quoteIdent(desiredColumn.Name),
					Reason:    "SQLite 的 ALTER TABLE ADD COLUMN 不允许表达式默认值，必须重建表",
				})
			default:
				actions = append(actions, Action{
					Kind:        ActionAddColumn,
					Object:      desiredTable.Name + "." + desiredColumn.Name,
					Table:       desiredTable.Name,
					Description: "添加可安全补齐的列 " + desiredColumn.Name + " 到表 " + desiredTable.Name,
					Statements: []string{
						`ALTER TABLE ` + quoteIdent(desiredTable.Name) + ` ADD COLUMN ` + desiredColumn.RawDefinition,
					},
				})
			}
			continue
		}
		diff := sqliteColumnDifference(desiredColumn, actualColumn)
		if diff != "" {
			operation := `重建表 ` + quoteIdent(desiredTable.Name) + ` 以变更列 ` + quoteIdent(desiredColumn.Name)
			if desiredColumn.Generated || actualColumn.Generated {
				operation = `重建表 ` + quoteIdent(desiredTable.Name) + ` 以变更生成列 ` + quoteIdent(desiredColumn.Name)
			}
			required = append(required, Required{
				Object:    desiredTable.Name + "." + desiredColumn.Name,
				Operation: operation,
				Reason:    diff + "；SQLite 修改列定义需要重建表",
			})
		}
	}
	for _, columnKey := range sortedColumnNames(actualTable) {
		actualColumn := actualTable.Columns[columnKey]
		if _, ok := desiredTable.Columns[columnKey]; ok {
			continue
		}
		required = append(required, Required{
			Object:    desiredTable.Name + "." + actualColumn.Name,
			Operation: `ALTER TABLE ` + quoteIdent(desiredTable.Name) + ` DROP COLUMN ` + quoteIdent(actualColumn.Name),
			Reason:    "列不在最新结构中，删除可能丢失数据，需要操作人员确认",
		})
	}

	if !sameStrings(desiredTable.PrimaryKey, actualTable.PrimaryKey) {
		required = append(required, Required{
			Object:    desiredTable.Name,
			Operation: `重建表 ` + quoteIdent(desiredTable.Name) + ` 以对齐主键约束`,
			Reason:    fmt.Sprintf("主键约束不同（期望 (%s)，实际 (%s)）", strings.Join(desiredTable.PrimaryKey, ","), strings.Join(actualTable.PrimaryKey, ",")),
		})
	}
	if !sameStrings(desiredTable.ForeignKeys, actualTable.ForeignKeys) {
		required = append(required, Required{
			Object:    desiredTable.Name,
			Operation: `重建表 ` + quoteIdent(desiredTable.Name) + ` 以对齐外键约束`,
			Reason:    "外键约束与最新结构不同，SQLite 需要重建表且可能影响现有数据",
		})
	}
	if !sameStrings(desiredTable.Uniques, actualTable.Uniques) {
		required = append(required, Required{
			Object:    desiredTable.Name,
			Operation: `重建表 ` + quoteIdent(desiredTable.Name) + ` 以对齐唯一约束`,
			Reason:    "唯一约束与最新结构不同，SQLite 需要重建表",
		})
	}
	if !sameStrings(desiredTable.Checks, actualTable.Checks) {
		required = append(required, Required{
			Object:    desiredTable.Name,
			Operation: `重建表 ` + quoteIdent(desiredTable.Name) + ` 以对齐检查约束`,
			Reason:    "表级检查约束与最新结构不同，SQLite 需要重建表",
		})
	}
	return actions, required
}

func sqliteColumnDifference(desired, actual *Column) string {
	var reasons []string
	if normalizeType(desired.Type) != normalizeType(actual.Type) {
		reasons = append(reasons, fmt.Sprintf("列类型不兼容（期望 %s，实际 %s）", desired.Type, actual.Type))
	}
	if desired.NotNull != actual.NotNull {
		if desired.NotNull {
			reasons = append(reasons, "列要求非空而现有结构允许为空")
		} else {
			reasons = append(reasons, "列允许为空而现有结构要求非空")
		}
	}
	if desired.HasDefault != actual.HasDefault || desired.HasDefault && desired.Default != actual.Default {
		reasons = append(reasons, "列默认值与最新结构不同")
	}
	if desired.Generated != actual.Generated {
		reasons = append(reasons, "生成列属性与最新结构不同")
	} else if desired.Generated {
		if desired.GeneratedKind != actual.GeneratedKind {
			reasons = append(reasons, "生成列存储方式不同")
		}
		if desired.GeneratedExpr != actual.GeneratedExpr {
			reasons = append(reasons, "生成列表达式不同")
		}
	}
	if !sameStrings(desired.Checks, actual.Checks) {
		reasons = append(reasons, "列级检查约束不同")
	}
	return strings.Join(reasons, "；")
}

func containsColumn(values []string, key string) bool {
	for _, value := range values {
		if value == key {
			return true
		}
	}
	return false
}

func planWith(plan *Plan, actions []Action, required []Required, extra ...Required) *Plan {
	required = append(required, extra...)
	sortActions(actions)
	plan.Actions = actions
	plan.Required = required
	return plan
}

func sortedTableNames(cat *Catalog) []string {
	names := make([]string, 0, len(cat.Tables))
	for name := range cat.Tables {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedColumnNames(table *Table) []string {
	names := make([]string, 0, len(table.Columns))
	for name := range table.Columns {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedIndexNames(cat *Catalog) []string {
	names := make([]string, 0, len(cat.Indexes))
	for name := range cat.Indexes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedTriggerKeys(cat *Catalog) []string {
	keys := make([]string, 0, len(cat.Triggers))
	for key := range cat.Triggers {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func pointerValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func ensureSemicolon(statement string) string {
	statement = strings.TrimSpace(statement)
	if statement == "" {
		return statement
	}
	if strings.HasSuffix(statement, ";") {
		return statement
	}
	return statement + ";"
}
