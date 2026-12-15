package schemadiff

import (
	"sort"
	"strings"
)

// orderedDesiredTables returns desired table keys with referenced tables before the
// tables that reference them, so missing tables can be created in foreign-key-safe
// order on PostgreSQL. Existing tables are included; they simply produce no action.
func orderedDesiredTables(desired, actual *Catalog) []string {
	missing := map[string]bool{}
	for key := range desired.Tables {
		if _, ok := actual.Tables[key]; !ok {
			if _, isOther := actual.NonTables[key]; !isOther {
				missing[key] = true
			}
		}
	}
	dependencies := map[string][]string{}
	for key, table := range desired.Tables {
		for _, target := range tableDependencies(table) {
			if missing[key] && missing[target] && target != key {
				dependencies[key] = append(dependencies[key], target)
			}
		}
		sort.Strings(dependencies[key])
	}
	keys := make([]string, 0, len(desired.Tables))
	for key := range desired.Tables {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	state := map[string]int{}
	var visit func(string)
	visit = func(key string) {
		if state[key] != 0 {
			return
		}
		state[key] = 1
		for _, dep := range dependencies[key] {
			if state[dep] == 0 {
				visit(dep)
			}
		}
		state[key] = 2
		out = append(out, key)
	}
	for _, key := range keys {
		visit(key)
	}
	return out
}

func tableDependencies(table *Table) []string {
	seen := map[string]bool{}
	var out []string
	if len(table.ForeignKeys) > 0 {
		for _, fk := range table.ForeignKeys {
			arrow := strings.Index(fk, "->")
			if arrow < 0 {
				continue
			}
			rest := fk[arrow+2:]
			open := strings.IndexByte(rest, '(')
			if open < 0 {
				continue
			}
			target := lowerKey(strings.TrimSpace(rest[:open]))
			if target != "" && !seen[target] {
				seen[target] = true
				out = append(out, target)
			}
		}
	}
	for _, constraint := range table.Constraints {
		if constraint.Type != "foreign_key" {
			continue
		}
		fields := strings.Fields(constraint.Definition)
		for index, field := range fields {
			if field != "references" || index+1 >= len(fields) {
				continue
			}
			target := lowerKey(fields[index+1])
			if cut := strings.IndexByte(target, '('); cut >= 0 {
				target = target[:cut]
			}
			target = unqualifiedIdent(target)
			if target != "" && !seen[target] {
				seen[target] = true
				out = append(out, target)
			}
			break
		}
	}
	return out
}
