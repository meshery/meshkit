package registry

import (
	"strings"
	"unicode"

	"gorm.io/gorm/clause"
)

// ResolveOrderColumn validates a caller-supplied order value against the
// allow-list of columns for the table being queried and returns the ORDER BY
// clause to apply.
//
// Accepted values are the snake_case column names in allowed, or their
// camelCase spellings (createdAt for created_at). The sort direction comes
// only from sort: "desc" orders descending, anything else orders ascending.
// Direction is never parsed out of the order value itself.
//
// Any other value — empty, unknown, or containing anything but a plain
// identifier — is rejected, and the caller falls back to its default ordering
// (ok is false). The column is emitted as a quoted, table-qualified
// identifier, so ordering by a column that also exists on a joined table
// (for example name or created_at) no longer fails with an ambiguous-column
// error.
func ResolveOrderColumn(orderOn, sort, table string, allowed map[string]string) (clause.OrderByColumn, bool) {
	if orderOn == "" {
		return clause.OrderByColumn{}, false
	}
	column, ok := allowed[foldOrderName(orderOn)]
	if !ok {
		return clause.OrderByColumn{}, false
	}
	return clause.OrderByColumn{
		Column: clause.Column{Table: table, Name: column},
		Desc:   sort == "desc",
	}, true
}

// foldOrderName converts a camelCase order value to its snake_case column
// spelling (createdAt becomes created_at). Values that are already snake_case
// pass through unchanged.
func foldOrderName(orderOn string) string {
	var b strings.Builder
	b.Grow(len(orderOn) + 4)
	for i, r := range orderOn {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
