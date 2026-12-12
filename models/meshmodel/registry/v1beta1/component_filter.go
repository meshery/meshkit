package v1beta1

import (
	"github.com/meshery/meshkit/database"
	"github.com/meshery/meshkit/models/meshmodel/entity"
	"github.com/meshery/meshkit/models/meshmodel/registry"
	"github.com/meshery/schemas/models/core"
	"github.com/meshery/schemas/models/v1beta1/category"
	"github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta3/component"
)

// componentOrderColumns lists the component_definition_dbs columns callers
// may order components by, keyed by the accepted order value. Anything else
// falls back to the default display_name ordering.
var componentOrderColumns = map[string]string{
	"display_name": "display_name",
	"created_at":   "created_at",
	"updated_at":   "updated_at",
	"version":      "version",
	"id":           "id",
	"status":       "status",
}

type ComponentFilter struct {
	Id           string
	Name         string
	APIVersion   string
	Greedy       bool //when set to true - instead of an exact match, name will be matched as a substring
	Trim         bool //when set to true - the schema is not returned
	DisplayName  string
	ModelName    string
	CategoryName string
	Version      string
	Sort         string //asc or desc. Default behavior is asc
	OrderOn      string
	Limit        int //If 0 or  unspecified then all records are returned and limit is not used
	Offset       int
	Annotations  string //When this query parameter is "true", only components with the "isAnnotation" property set to true are returned. When this query parameter is "false", all components except those considered to be annotation components are returned. Any other value of the query parameter results in both annotations as well as non-annotation models being returned.
	Status       string
}

type componentDefinitionWithModel struct {
	ComponentDefinitionDB component.ComponentDefinition `gorm:"embedded"`
	ModelDB               model.ModelDefinition         `gorm:"embedded"`
	CategoryDB            category.CategoryDefinition   `gorm:"embedded"`
	ConnectionDB          connection.Connection         `gorm:"embedded"`
}

func (cf *ComponentFilter) GetById(db *database.Handler) (entity.Entity, error) {
	c := &component.ComponentDefinition{}
	err := db.First(c, "id = ?", cf.Id).Error
	if err != nil {
		return nil, registry.ErrGetById(err, cf.Id)
	}
	return c, err
}

// Create the filter from map[string]interface{}
func (cf *ComponentFilter) Create(m map[string]interface{}) {
	if m == nil {
		return
	}
	cf.Name = m["name"].(string)
}

func countUniqueComponents(components []componentDefinitionWithModel) int {
	set := make(map[string]struct{})
	for _, compWithModel := range components {
		key := compWithModel.ComponentDefinitionDB.Component.Kind + "@" + compWithModel.ComponentDefinitionDB.Component.Version + "@" + compWithModel.ModelDB.Name + "@" + compWithModel.ModelDB.Model.Version
		if _, ok := set[key]; !ok {
			set[key] = struct{}{}
		}
	}
	return len(set)
}

func componentSelectClause(db *database.Handler, trim bool) string {
	if !trim {
		return "component_definition_dbs.*, model_dbs.*,category_dbs.*, connections.*"
	}

	// Strip the multi-KB component.schema JSON at the database layer so Trim queries
	// do not transfer or unmarshal full schemas only to discard them in Go.
	// On Postgres, Component.Component uses `serializer:json` (written via encoding/json),
	// so stored non-empty values are valid JSON (existing `->>'kind'` filters already rely on this).
	componentExpr := "CASE WHEN json_valid(CAST(component_definition_dbs.component AS TEXT)) THEN json_remove(CAST(component_definition_dbs.component AS TEXT), '$.schema') ELSE component_definition_dbs.component END AS component"
	if db.Dialector != nil && db.Name() == "postgres" {
		componentExpr = "CASE WHEN component_definition_dbs.component IS NOT NULL AND octet_length(component_definition_dbs.component) > 0 THEN convert_to((convert_from(component_definition_dbs.component, 'UTF8')::jsonb - 'schema')::text, 'UTF8') ELSE component_definition_dbs.component END AS component"
	}

	return "component_definition_dbs.id, component_definition_dbs.schema_version, component_definition_dbs.version, " +
		"component_definition_dbs.display_name, component_definition_dbs.description, component_definition_dbs.format, " +
		"component_definition_dbs.styles, component_definition_dbs.capabilities, component_definition_dbs.status, " +
		"component_definition_dbs.metadata, component_definition_dbs.configuration, " + componentExpr + ", " +
		"component_definition_dbs.created_at, component_definition_dbs.updated_at, component_definition_dbs.deleted_at, " +
		"component_definition_dbs.model_id, model_dbs.*, category_dbs.*, connections.*"
}

func (componentFilter *ComponentFilter) Get(db *database.Handler) ([]entity.Entity, int64, int, error) {
	var componentDefinitionsWithModel []componentDefinitionWithModel
	finder := db.Model(&component.ComponentDefinition{}).
		Select(componentSelectClause(db, componentFilter.Trim)).
		Joins("JOIN model_dbs ON component_definition_dbs.model_id = model_dbs.id").
		Joins("JOIN category_dbs ON model_dbs.category_id = category_dbs.id").
		Joins("JOIN connections ON connections.id = model_dbs.connection_id")

	componentStatus := "enabled"
	if componentFilter.Status != "" {
		componentStatus = componentFilter.Status
	}
	finder = finder.Where("component_definition_dbs.status = ?", componentStatus)

	if componentFilter.Greedy {
		if componentFilter.Name != "" && componentFilter.DisplayName != "" {
			finder = finder.Where("component_definition_dbs.component->>'kind' LIKE ? OR display_name LIKE ?", "%"+componentFilter.Name+"%", componentFilter.DisplayName+"%")
		} else if componentFilter.Name != "" {
			finder = finder.Where("component_definition_dbs.component->>'kind' LIKE ?", "%"+componentFilter.Name+"%")
		} else if componentFilter.DisplayName != "" {
			finder = finder.Where("component_definition_dbs.display_name LIKE ?", "%"+componentFilter.DisplayName+"%")
		}
	} else {
		if componentFilter.Name != "" {
			finder = finder.Where("component_definition_dbs.component->>'kind'  = ?", componentFilter.Name)
		}
		if componentFilter.DisplayName != "" {
			finder = finder.Where("component_definition_dbs.display_name = ?", componentFilter.DisplayName)
		}
	}

	if componentFilter.ModelName != "" && componentFilter.ModelName != "all" {
		finder = finder.Where("model_dbs.name = ?", componentFilter.ModelName)
	}

	switch componentFilter.Annotations {
	case "true":
		finder = finder.Where("component_definition_dbs.metadata->>'isAnnotation' = true")
	case "false":
		finder = finder.Where("component_definition_dbs.metadata->>'isAnnotation' = false")
	}

	if componentFilter.APIVersion != "" {
		finder = finder.Where("component_definition_dbs.component->>'version'  = ?", componentFilter.APIVersion)
	}
	if componentFilter.CategoryName != "" {
		finder = finder.Where("category_dbs.name = ?", componentFilter.CategoryName)
	}
	if componentFilter.Version != "" {
		finder = finder.Where("model_dbs.model->>'version' = ?", componentFilter.Version)
	}
	if componentFilter.Id != "" {
		finder = finder.Where("component_definition_dbs.id = ?", componentFilter.Id)
	}
	if orderColumn, ok := registry.ResolveOrderColumn(componentFilter.OrderOn, componentFilter.Sort, "component_definition_dbs", componentOrderColumns); ok {
		finder = finder.Order(orderColumn)
	} else {
		finder = finder.Order("display_name")
	}

	var count int64
	if err := finder.Count(&count).Error; err != nil {
		return nil, 0, 0, err
	}

	finder = finder.Offset(componentFilter.Offset)
	if componentFilter.Limit != 0 {
		finder = finder.Limit(componentFilter.Limit)
	}
	err := finder.
		Scan(&componentDefinitionsWithModel).Error
	if err != nil {
		return nil, 0, 0, err
	}

	defs := make([]entity.Entity, 0, len(componentDefinitionsWithModel))

	for _, cm := range componentDefinitionsWithModel {
		if componentFilter.Trim {
			cm.ComponentDefinitionDB.Component.Schema = ""
		}

		cd := cm.ComponentDefinitionDB
		m := cm.ModelDB
		m.Category = cm.CategoryDB
		m.Registrant = cm.ConnectionDB
		// Models are stored as v1beta1; the component embeds a v1beta2 model.
		cd.Model = registry.ModelDefinitionToV1beta2(m)
		defs = append(defs, &cd)
	}

	// The four-table `SELECT *` scan above does not apply the json serializer to
	// the component's `styles` column: GORM cannot resolve the serializer through
	// a multi-embedded composite scan, so every scanned ComponentDefinition.Styles
	// comes back nil even though the column holds valid JSON. Re-hydrate it with a
	// simple single-table query, which applies the serializer correctly, so the
	// meshmodel API serves component-level icons/colors instead of null styles.
	if err := hydrateComponentStyles(db, defs); err != nil {
		return nil, 0, 0, err
	}

	uniqueCount := countUniqueComponents(componentDefinitionsWithModel)

	return defs, count, uniqueCount, nil
}

// hydrateComponentStyles reloads the serializer-backed `styles` for the given
// components (see Get). It only touches components whose Styles is nil, so it is
// a no-op once the underlying multi-table scan is able to populate them. The
// query error is returned so callers can surface it rather than silently serving
// null styles.
func hydrateComponentStyles(db *database.Handler, defs []entity.Entity) error {
	seen := make(map[core.Uuid]struct{}, len(defs))
	ids := make([]core.Uuid, 0, len(defs))
	for _, e := range defs {
		cd, ok := e.(*component.ComponentDefinition)
		if !ok || cd.Styles != nil {
			continue
		}
		if _, dup := seen[cd.ID]; dup {
			continue
		}
		seen[cd.ID] = struct{}{}
		ids = append(ids, cd.ID)
	}
	if len(ids) == 0 {
		return nil
	}

	var rows []component.ComponentDefinition
	for start := 0; start < len(ids); start += modelIDBatchSize {
		end := start + modelIDBatchSize
		if end > len(ids) {
			end = len(ids)
		}
		var batch []component.ComponentDefinition
		if err := db.Model(&component.ComponentDefinition{}).
			Select("id", "styles").
			Find(&batch, "id IN ?", ids[start:end]).Error; err != nil {
			return err
		}
		rows = append(rows, batch...)
	}

	stylesByID := make(map[core.Uuid]*component.ComponentDefinition, len(rows))
	for i := range rows {
		stylesByID[rows[i].ID] = &rows[i]
	}
	for _, e := range defs {
		cd, ok := e.(*component.ComponentDefinition)
		if !ok || cd.Styles != nil {
			continue
		}
		if src := stylesByID[cd.ID]; src != nil {
			cd.Styles = src.Styles
		}
	}
	return nil
}
