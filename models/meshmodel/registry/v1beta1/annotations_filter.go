package v1beta1

import "github.com/meshery/meshkit/database"

// annotationsWhereClause builds a dialect-aware SQL WHERE predicate for filtering
// registry entities by metadata.isAnnotation.
// Callers must pass only constant table names (e.g. "model_dbs", "component_definition_dbs").
func annotationsWhereClause(db *database.Handler, table string, wantAnnotation bool) string {
	col := table + ".metadata"
	if db != nil && db.Dialector != nil && db.Name() == "postgres" {
		if wantAnnotation {
			return "CASE WHEN " + col + " IS NOT NULL AND octet_length(" + col + ") > 0 THEN (convert_from(" + col + ", 'UTF8')::jsonb->'isAnnotation') IS NOT DISTINCT FROM 'true'::jsonb ELSE false END"
		}
		return "CASE WHEN " + col + " IS NOT NULL AND octet_length(" + col + ") > 0 THEN (convert_from(" + col + ", 'UTF8')::jsonb->'isAnnotation') IS DISTINCT FROM 'true'::jsonb ELSE true END"
	}

	if wantAnnotation {
		return "CASE WHEN json_valid(CAST(" + col + " AS TEXT)) THEN COALESCE(json_type(CAST(" + col + " AS TEXT), '$.isAnnotation'), '') = 'true' ELSE 0 END"
	}
	return "CASE WHEN json_valid(CAST(" + col + " AS TEXT)) THEN COALESCE(json_type(CAST(" + col + " AS TEXT), '$.isAnnotation'), '') <> 'true' ELSE 1 END"
}
