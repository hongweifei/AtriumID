package schemadiff

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/atrium-platform/atrium/internal/platform/database"
)

var createFunctionRE = regexp.MustCompile(`(?is)\bCREATE\s+FUNCTION\b`)

// BuildPostgresDesired applies the latest PostgreSQL schema into a temporary schema on
// q, introspects the desired catalog, then drops the temporary schema and restores the
// actual search_path. q must be a transaction executor; the caller must roll back on
// any error.
func BuildPostgresDesired(ctx context.Context, q database.Executor, desiredSchema, actualSchema string, script *Script) (*Catalog, error) {
	if _, err := q.Exec(ctx, "CREATE SCHEMA "+quoteIdent(desiredSchema)); err != nil {
		return nil, fmt.Errorf("schemadiff: create desired schema: %w", err)
	}
	if _, err := q.Exec(ctx, "SET LOCAL search_path = "+quoteIdent(desiredSchema)); err != nil {
		return nil, fmt.Errorf("schemadiff: set desired search_path: %w", err)
	}
	for _, statement := range script.Statements {
		if _, err := q.Exec(ctx, statement); err != nil {
			return nil, fmt.Errorf("schemadiff: execute desired PostgreSQL schema statement: %w", err)
		}
	}
	desired, err := InspectPostgres(ctx, q, desiredSchema)
	if err != nil {
		return nil, err
	}
	if _, err := q.Exec(ctx, "DROP SCHEMA "+quoteIdent(desiredSchema)+" CASCADE"); err != nil {
		return nil, fmt.Errorf("schemadiff: drop desired schema: %w", err)
	}
	if _, err := q.Exec(ctx, "SET LOCAL search_path = "+quoteIdent(actualSchema)); err != nil {
		return nil, fmt.Errorf("schemadiff: restore search_path: %w", err)
	}
	if err := attachPostgresRaw(desired, script); err != nil {
		return nil, err
	}
	return desired, nil
}

func attachPostgresRaw(cat *Catalog, script *Script) error {
	for _, table := range cat.Tables {
		if raw, ok := script.Tables[tableKey(table.Name)]; ok {
			table.SQL = raw
			parsed, err := parseTableSQL(raw)
			if err != nil {
				return schemaParseError("parse PostgreSQL table "+table.Name, err)
			}
			for colKey, column := range table.Columns {
				if parsedColumn, ok := parsed.Columns[colKey]; ok {
					column.RawDefinition = parsedColumn.RawDefinition
					column.HasPrimaryKey = parsedColumn.HasPrimaryKey
					column.HasUnique = parsedColumn.HasUnique
					column.HasReferences = parsedColumn.HasReferences
					column.HasCheck = parsedColumn.HasCheck
					column.Checks = parsedColumn.Checks
				}
			}
		}
	}
	for _, index := range cat.Indexes {
		if raw, ok := script.Indexes[lowerKey(index.Name)]; ok {
			index.SQL = ensureSemicolon(raw)
		}
	}
	for _, trigger := range cat.Triggers {
		if raw, ok := script.Triggers[triggerKey(trigger.Table, trigger.Name)]; ok {
			trigger.SQL = ensureSemicolon(raw)
		}
	}
	for _, function := range cat.Functions {
		if raw, ok := script.Functions[lowerKey(function.Name)]; ok {
			function.SQL = ensureSemicolon(raw)
		}
	}
	return nil
}

// InspectPostgres introspects the PostgreSQL catalog in schemaName.
func InspectPostgres(ctx context.Context, q database.Executor, schemaName string) (*Catalog, error) {
	cat := newCatalog()
	rows, err := q.Query(ctx,
		`SELECT c.relname, c.relkind::text
		   FROM pg_class c
		   JOIN pg_namespace n ON n.oid = c.relnamespace
		  WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
		  ORDER BY c.relname`, schemaName)
	if err != nil {
		return nil, fmt.Errorf("schemadiff: list PostgreSQL relations: %w", err)
	}
	type relation struct {
		name string
		kind string
	}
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
		if rel.kind != "r" && rel.kind != "p" {
			cat.NonTables[lowerKey(rel.name)] = pgRelationKind(rel.kind)
			continue
		}
		table, err := inspectPostgresTable(ctx, q, schemaName, rel.name)
		if err != nil {
			return nil, err
		}
		cat.Tables[tableKey(table.Name)] = table
	}
	if err := inspectPostgresConstraints(ctx, q, schemaName, cat); err != nil {
		return nil, err
	}
	if err := inspectPostgresIndexes(ctx, q, schemaName, cat); err != nil {
		return nil, err
	}
	if err := inspectPostgresTriggers(ctx, q, schemaName, cat); err != nil {
		return nil, err
	}
	if err := inspectPostgresFunctions(ctx, q, schemaName, cat); err != nil {
		return nil, err
	}
	return cat, nil
}

func pgRelationKind(kind string) string {
	switch kind {
	case "v":
		return "视图"
	case "m":
		return "物化视图"
	case "f":
		return "外部表"
	case "S":
		return "序列"
	default:
		return "对象类型 " + kind
	}
}

func inspectPostgresTable(ctx context.Context, q database.Executor, schemaName, tableName string) (*Table, error) {
	rows, err := q.Query(ctx,
		`SELECT a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull,
		        a.attgenerated::text, a.attidentity::text,
		        COALESCE(pg_get_expr(ad.adbin, ad.adrelid), ''), COALESCE(ad.adbin IS NOT NULL, false)
		   FROM pg_attribute a
		   JOIN pg_class c ON c.oid = a.attrelid
		   JOIN pg_namespace n ON n.oid = c.relnamespace
		   LEFT JOIN pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
		  WHERE n.nspname = $1 AND c.relname = $2 AND a.attnum > 0 AND NOT a.attisdropped
		  ORDER BY a.attnum`, schemaName, tableName)
	if err != nil {
		return nil, fmt.Errorf("schemadiff: inspect PostgreSQL columns of %s: %w", tableName, err)
	}
	table := newTable(tableName)
	for rows.Next() {
		var (
			name, typ, generated, identity, expr string
			notNull, hasExpr                     bool
		)
		if err := rows.Scan(&name, &typ, &notNull, &generated, &identity, &expr, &hasExpr); err != nil {
			rows.Close()
			return nil, fmt.Errorf("schemadiff: scan PostgreSQL column of %s: %w", tableName, err)
		}
		column := &Column{
			Name:    name,
			Type:    strings.TrimSpace(typ),
			NotNull: notNull,
		}
		if generated != "" {
			column.Generated = true
			column.GeneratedExpr = normalizePgExpression(expr, schemaName)
			if generated == "v" {
				column.GeneratedKind = "VIRTUAL"
			} else {
				column.GeneratedKind = "STORED"
			}
		} else if hasExpr {
			column.HasDefault = true
			column.Default = normalizePgExpression(expr, schemaName)
		}
		table.Columns[lowerKey(name)] = column
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return table, nil
}

func inspectPostgresConstraints(ctx context.Context, q database.Executor, schemaName string, cat *Catalog) error {
	rows, err := q.Query(ctx,
		`SELECT c.relname, con.conname, con.contype::text, pg_get_constraintdef(con.oid),
		        COALESCE((SELECT string_agg(a.attname, ',' ORDER BY k.ord)
		                    FROM unnest(con.conkey) WITH ORDINALITY AS k(attnum, ord)
		                    JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum), '')
		   FROM pg_constraint con
		   JOIN pg_class c ON c.oid = con.conrelid
		   JOIN pg_namespace n ON n.oid = c.relnamespace
		  WHERE n.nspname = $1 AND con.contype IN ('p', 'u', 'f', 'c')
		  ORDER BY c.relname, con.contype, con.conname`, schemaName)
	if err != nil {
		return fmt.Errorf("schemadiff: list PostgreSQL constraints: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var tableName, name, kind, definition, columns string
		if err := rows.Scan(&tableName, &name, &kind, &definition, &columns); err != nil {
			return err
		}
		table, ok := cat.Tables[tableKey(tableName)]
		if !ok {
			continue
		}
		constraintType := pgConstraintType(kind)
		var columnsList []string
		if strings.TrimSpace(columns) != "" {
			for _, part := range strings.Split(columns, ",") {
				columnsList = append(columnsList, lowerKey(part))
			}
		}
		key := constraintKey(tableName, constraintType, name)
		table.Constraints[key] = &Constraint{
			Name:       name,
			Table:      tableName,
			Type:       constraintType,
			Definition: normalizePgExpression(definition, schemaName),
			Columns:    columnsList,
		}
	}
	return rows.Err()
}

func pgConstraintType(kind string) string {
	switch kind {
	case "p":
		return "primary_key"
	case "u":
		return "unique"
	case "f":
		return "foreign_key"
	case "c":
		return "check"
	default:
		return kind
	}
}

func inspectPostgresIndexes(ctx context.Context, q database.Executor, schemaName string, cat *Catalog) error {
	rows, err := q.Query(ctx,
		`SELECT i.relname, t.relname, pg_get_indexdef(i.oid)
		   FROM pg_index ix
		   JOIN pg_class i ON i.oid = ix.indexrelid
		   JOIN pg_class t ON t.oid = ix.indrelid
		   JOIN pg_namespace n ON n.oid = t.relnamespace
		  WHERE n.nspname = $1
		    AND NOT EXISTS (SELECT 1 FROM pg_constraint con WHERE con.conindid = i.oid)
		  ORDER BY i.relname`, schemaName)
	if err != nil {
		return fmt.Errorf("schemadiff: list PostgreSQL indexes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, table, definition string
		if err := rows.Scan(&name, &table, &definition); err != nil {
			return err
		}
		cat.Indexes[lowerKey(name)] = &Index{
			Name:       name,
			Table:      table,
			Definition: normalizePgExpression(definition, schemaName),
		}
	}
	return rows.Err()
}

func inspectPostgresTriggers(ctx context.Context, q database.Executor, schemaName string, cat *Catalog) error {
	rows, err := q.Query(ctx,
		`SELECT t.relname, tg.tgname, pg_get_triggerdef(tg.oid)
		   FROM pg_trigger tg
		   JOIN pg_class t ON t.oid = tg.tgrelid
		   JOIN pg_namespace n ON n.oid = t.relnamespace
		  WHERE n.nspname = $1 AND NOT tg.tgisinternal
		  ORDER BY t.relname, tg.tgname`, schemaName)
	if err != nil {
		return fmt.Errorf("schemadiff: list PostgreSQL triggers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var table, name, definition string
		if err := rows.Scan(&table, &name, &definition); err != nil {
			return err
		}
		cat.Triggers[triggerKey(table, name)] = &Trigger{
			Name:       name,
			Table:      table,
			Definition: normalizePgExpression(definition, schemaName),
		}
	}
	return rows.Err()
}

func inspectPostgresFunctions(ctx context.Context, q database.Executor, schemaName string, cat *Catalog) error {
	rows, err := q.Query(ctx,
		`SELECT p.proname, pg_get_function_identity_arguments(p.oid), l.lanname, p.prosrc,
		        format_type(p.prorettype, -1), p.provolatile::text, p.prosecdef,
		        p.prokind::text, COALESCE(array_to_string(p.proconfig, '|'), '')
		   FROM pg_proc p
		   JOIN pg_namespace n ON n.oid = p.pronamespace
		   JOIN pg_language l ON l.oid = p.prolang
		  WHERE n.nspname = $1
		  ORDER BY p.proname, pg_get_function_identity_arguments(p.oid)`, schemaName)
	if err != nil {
		return fmt.Errorf("schemadiff: list PostgreSQL functions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, args, language, source, result, volatility, kind, config string
		var securityDefiner bool
		if err := rows.Scan(&name, &args, &language, &source, &result, &volatility, &securityDefiner, &kind, &config); err != nil {
			return err
		}
		key := lowerKey(name) + "(" + normalizeSQL(args) + ")"
		definition := strings.Join([]string{
			lowerKey(language),
			normalizeType(result),
			volatility,
			fmt.Sprintf("%t", securityDefiner),
			kind,
			normalizeSQL(source),
			normalizeSQL(config),
		}, "|")
		cat.Functions[key] = &Function{
			Name:       name,
			Key:        key,
			Definition: definition,
		}
	}
	return rows.Err()
}

// PlanPostgres compares desired and actual PostgreSQL catalogs and returns the plan.
func PlanPostgres(desired, actual *Catalog) (*Plan, error) {
	plan := &Plan{Dialect: database.DialectPostgres}
	var actions []Action
	var required []Required

	// Functions first so triggers can reference them.
	for _, key := range sortedFunctionKeys(desired) {
		desiredFunction := desired.Functions[key]
		actualFunction, exists := actual.Functions[key]
		if !exists {
			signatureChanged := false
			for _, existing := range actual.Functions {
				if lowerKey(existing.Name) == lowerKey(desiredFunction.Name) {
					signatureChanged = true
					break
				}
			}
			if signatureChanged {
				args := strings.TrimPrefix(desiredFunction.Key, lowerKey(desiredFunction.Name))
				required = append(required, Required{
					Object:    desiredFunction.Name,
					Operation: `DROP FUNCTION ` + desiredFunction.Name + args,
					Reason:    "函数签名与最新结构不同，需要操作人员确认后重建函数",
				})
				continue
			}
			if desiredFunction.SQL == "" {
				return nil, fmt.Errorf("schemadiff: missing raw statement for desired function %s", desiredFunction.Name)
			}
			actions = append(actions, Action{
				Kind:        ActionCreateFunction,
				Object:      desiredFunction.Name,
				Description: "创建缺失的函数 " + desiredFunction.Name,
				Statements:  []string{desiredFunction.SQL},
			})
			continue
		}
		if actualFunction.Definition != desiredFunction.Definition {
			if desiredFunction.SQL == "" {
				return nil, fmt.Errorf("schemadiff: missing raw statement for desired function %s", desiredFunction.Name)
			}
			actions = append(actions, Action{
				Kind:        ActionReplaceFunction,
				Object:      desiredFunction.Name,
				Description: "重建定义已变化的函数 " + desiredFunction.Name,
				Statements:  []string{createOrReplaceFunction(desiredFunction.SQL)},
			})
		}
	}
	for _, key := range sortedFunctionKeys(actual) {
		if _, ok := desired.Functions[key]; ok {
			continue
		}
		notesFunction := actual.Functions[key]
		if !hasFunctionName(desired, notesFunction.Name) {
			plan.Notes = append(plan.Notes, "保留现有额外函数 "+notesFunction.Name+"，不自动删除")
		}
	}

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
			if desiredTable.SQL == "" {
				return nil, fmt.Errorf("schemadiff: missing raw statement for desired table %s", desiredTable.Name)
			}
			actions = append(actions, Action{
				Kind:        ActionCreateTable,
				Object:      desiredTable.Name,
				Table:       desiredTable.Name,
				Description: "创建缺失的表 " + desiredTable.Name,
				Statements:  []string{ensureSemicolon(desiredTable.SQL)},
			})
			continue
		}
		tableActions, tableRequired := planPostgresTable(desiredTable, actualTable)
		actions = append(actions, tableActions...)
		required = append(required, tableRequired...)
	}
	for _, tableKeyValue := range sortedTableNames(actual) {
		if _, ok := desired.Tables[tableKeyValue]; !ok {
			plan.Notes = append(plan.Notes, "保留现有额外表 "+actual.Tables[tableKeyValue].Name+"，不自动删除")
		}
	}

	for _, key := range sortedIndexNames(desired) {
		desiredIndex := desired.Indexes[key]
		actualIndex, exists := actual.Indexes[key]
		if !exists {
			if desiredIndex.SQL == "" {
				return nil, fmt.Errorf("schemadiff: missing raw statement for desired index %s", desiredIndex.Name)
			}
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
			if desiredIndex.SQL == "" {
				return nil, fmt.Errorf("schemadiff: missing raw statement for desired index %s", desiredIndex.Name)
			}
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

	for _, key := range sortedTriggerKeys(desired) {
		desiredTrigger := desired.Triggers[key]
		actualTrigger, exists := actual.Triggers[key]
		if !exists {
			if desiredTrigger.SQL == "" {
				return nil, fmt.Errorf("schemadiff: missing raw statement for desired trigger %s", desiredTrigger.Name)
			}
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
			if desiredTrigger.SQL == "" {
				return nil, fmt.Errorf("schemadiff: missing raw statement for desired trigger %s", desiredTrigger.Name)
			}
			actions = append(actions, Action{
				Kind:        ActionReplaceTrigger,
				Object:      desiredTrigger.Name,
				Table:       desiredTrigger.Table,
				Description: "重建定义已变化的触发器 " + desiredTrigger.Name,
				Statements: []string{
					`DROP TRIGGER IF EXISTS ` + quoteIdent(actualTrigger.Name) + ` ON ` + quoteIdent(actualTrigger.Table),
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
			Operation: `DROP TRIGGER IF EXISTS ` + quoteIdent(actualTrigger.Name) + ` ON ` + quoteIdent(actualTrigger.Table),
			Reason:    "触发器不在最新结构中，可能改变业务数据，需要操作人员确认后删除",
		})
	}

	sortActions(actions)
	plan.Actions = actions
	plan.Required = required
	return plan, nil
}

func planPostgresTable(desiredTable, actualTable *Table) ([]Action, []Required) {
	var actions []Action
	var required []Required
	missingColumns := map[string]*Column{}
	safeMissing := map[string]bool{}

	for _, columnKey := range sortedColumnNames(desiredTable) {
		desiredColumn := desiredTable.Columns[columnKey]
		actualColumn, exists := actualTable.Columns[columnKey]
		if !exists {
			missingColumns[columnKey] = desiredColumn
			switch {
			case desiredColumn.Generated:
				required = append(required, Required{
					Object:    desiredTable.Name + "." + desiredColumn.Name,
					Operation: `ALTER TABLE ` + quoteIdent(desiredTable.Name) + ` ADD COLUMN ` + desiredColumn.RawDefinition,
					Reason:    "新增列是生成列，需要操作人员确认兼容性和回填成本后处理",
				})
			case desiredColumn.HasPrimaryKey || desiredColumn.HasUnique || desiredColumn.HasReferences || containsColumn(desiredTable.PrimaryKey, columnKey):
				required = append(required, Required{
					Object:    desiredTable.Name + "." + desiredColumn.Name,
					Operation: `ALTER TABLE ` + quoteIdent(desiredTable.Name) + ` ADD COLUMN ` + desiredColumn.RawDefinition,
					Reason:    "新增列带有主键、唯一或外键约束，需要操作人员确认约束与现有数据",
				})
			case desiredColumn.NotNull && !desiredColumn.HasDefault:
				required = append(required, Required{
					Object:    desiredTable.Name + "." + desiredColumn.Name,
					Operation: `ALTER TABLE ` + quoteIdent(desiredTable.Name) + ` ADD COLUMN ` + desiredColumn.RawDefinition,
					Reason:    "新增列要求非空且没有默认值，现有数据无法直接补齐",
				})
			default:
				if desiredColumn.RawDefinition == "" {
					return actions, append(required, Required{
						Object:    desiredTable.Name + "." + desiredColumn.Name,
						Operation: `ALTER TABLE ` + quoteIdent(desiredTable.Name) + ` ADD COLUMN ` + quoteIdent(desiredColumn.Name),
						Reason:    "无法解析最新结构中该列的定义",
					})
				}
				safeMissing[columnKey] = true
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
		if diff, operation := postgresColumnDifference(desiredTable.Name, desiredColumn, actualColumn); diff != "" {
			required = append(required, Required{
				Object:    desiredTable.Name + "." + desiredColumn.Name,
				Operation: operation,
				Reason:    diff,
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

	// Constraints on existing tables.
	for _, key := range sortedConstraintKeys(desiredTable) {
		desiredConstraint := desiredTable.Constraints[key]
		actualConstraint, exists := actualTable.Constraints[key]
		if exists {
			if actualConstraint.Definition != desiredConstraint.Definition {
				required = append(required, Required{
					Object: desiredTable.Name + "." + desiredConstraint.Name,
					Operation: `ALTER TABLE ` + quoteIdent(desiredTable.Name) +
						` DROP CONSTRAINT ` + quoteIdent(actualConstraint.Name) + `; ALTER TABLE ` +
						quoteIdent(desiredTable.Name) + ` ADD CONSTRAINT ` + quoteIdent(desiredConstraint.Name) + ` ` + desiredConstraint.Definition,
					Reason: "约束定义与最新结构不同，需要操作人员确认后重建",
				})
			}
			continue
		}
		if desiredConstraint.Type == "check" && constraintCreatedByMissingColumn(desiredConstraint, desiredTable, missingColumns, safeMissing) {
			continue
		}
		required = append(required, Required{
			Object:    desiredTable.Name + "." + desiredConstraint.Name,
			Operation: `ALTER TABLE ` + quoteIdent(desiredTable.Name) + ` ADD CONSTRAINT ` + quoteIdent(desiredConstraint.Name) + ` ` + desiredConstraint.Definition,
			Reason:    "最新结构包含现有表缺失的约束，需要操作人员确认现有数据满足约束后添加",
		})
	}
	for _, key := range sortedConstraintKeys(actualTable) {
		actualConstraint := actualTable.Constraints[key]
		if _, ok := desiredTable.Constraints[key]; ok {
			continue
		}
		required = append(required, Required{
			Object:    desiredTable.Name + "." + actualConstraint.Name,
			Operation: `ALTER TABLE ` + quoteIdent(desiredTable.Name) + ` DROP CONSTRAINT ` + quoteIdent(actualConstraint.Name),
			Reason:    "约束不在最新结构中，删除可能影响业务完整性，需要操作人员确认",
		})
	}
	return actions, required
}

func postgresColumnDifference(table string, desired, actual *Column) (reason, operation string) {
	if normalizeType(desired.Type) != normalizeType(actual.Type) {
		return fmt.Sprintf("列类型不兼容（期望 %s，实际 %s）", desired.Type, actual.Type),
			`ALTER TABLE ` + quoteIdent(table) + ` ALTER COLUMN ` + quoteIdent(desired.Name) + ` TYPE ` + desired.Type
	}
	if desired.NotNull != actual.NotNull {
		reason := "列允许为空而现有结构要求非空"
		op := `ALTER TABLE ` + quoteIdent(table) + ` ALTER COLUMN ` + quoteIdent(desired.Name) + ` DROP NOT NULL`
		if desired.NotNull {
			reason = "列要求非空而现有结构允许为空"
			op = `ALTER TABLE ` + quoteIdent(table) + ` ALTER COLUMN ` + quoteIdent(desired.Name) + ` SET NOT NULL`
		}
		return reason, op
	}
	if desired.HasDefault != actual.HasDefault || desired.HasDefault && desired.Default != actual.Default {
		if desired.HasDefault {
			return "列默认值与最新结构不同", `ALTER TABLE ` + quoteIdent(table) + ` ALTER COLUMN ` + quoteIdent(desired.Name) + ` SET DEFAULT ` + desired.Default
		}
		return "列默认值与最新结构不同", `ALTER TABLE ` + quoteIdent(table) + ` ALTER COLUMN ` + quoteIdent(desired.Name) + ` DROP DEFAULT`
	}
	if desired.Generated != actual.Generated || desired.Generated && (desired.GeneratedKind != actual.GeneratedKind || desired.GeneratedExpr != actual.GeneratedExpr) {
		return "生成列定义与最新结构不同，需要操作人员确认后重建列",
			`ALTER TABLE ` + quoteIdent(table) + ` 重建生成列 ` + quoteIdent(desired.Name)
	}
	return "", ""
}

func constraintCreatedByMissingColumn(constraint *Constraint, desiredTable *Table, missing map[string]*Column, safe map[string]bool) bool {
	if len(constraint.Columns) == 0 {
		return false
	}
	hasCheck := false
	for _, columnKey := range constraint.Columns {
		if _, isMissing := missing[columnKey]; !isMissing {
			return false
		}
		if !safe[columnKey] {
			return false
		}
		if column := desiredTable.Columns[columnKey]; column != nil && column.HasCheck {
			hasCheck = true
		}
	}
	return hasCheck
}

func createOrReplaceFunction(statement string) string {
	loc := createFunctionRE.FindStringIndex(statement)
	if loc == nil {
		return statement
	}
	return statement[:loc[0]] + "CREATE OR REPLACE FUNCTION" + statement[loc[1]:]
}

func sortedFunctionKeys(cat *Catalog) []string {
	keys := make([]string, 0, len(cat.Functions))
	for key := range cat.Functions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func hasFunctionName(cat *Catalog, name string) bool {
	for _, fn := range cat.Functions {
		if lowerKey(fn.Name) == lowerKey(name) {
			return true
		}
	}
	return false
}

func sortedConstraintKeys(table *Table) []string {
	keys := make([]string, 0, len(table.Constraints))
	for key := range table.Constraints {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
