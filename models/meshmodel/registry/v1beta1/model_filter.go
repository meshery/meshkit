package v1beta1

import (
	"github.com/meshery/meshkit/database"
	"github.com/meshery/meshkit/models/meshmodel/entity"
	"github.com/meshery/meshkit/models/meshmodel/registry"
	"github.com/meshery/schemas/models/core"
	"github.com/meshery/schemas/models/v1alpha3/relationship"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta3/component"
)

// modelOrderColumns lists the model_dbs columns callers may order models by,
// keyed by the accepted order value. Anything else falls back to the default
// display_name ordering.
var modelOrderColumns = map[string]string{
	"display_name": "display_name",
	"name":         "name",
	"created_at":   "created_at",
	"updated_at":   "updated_at",
	"version":      "version",
	"id":           "id",
	"status":       "status",
}

type ModelFilter struct {
	Id          string
	Name        string
	Registrant  string //name of the registrant for a given model
	DisplayName string //If Name is already passed, avoid passing Display name unless greedy=true, else the filter will translate to an AND returning only the models where name and display name match exactly. Ignore, if this behavior is expected.
	Greedy      bool   //when set to true - instead of an exact match, name will be prefix matched. Also an OR will be performed of name and display_name
	Version     string
	Category    string
	OrderOn     string
	Sort        string //asc or desc. Default behavior is asc
	Limit       int    //If 0 or unspecified then all records are returned and limit is not used
	Offset      int
	Annotations string //When this query parameter is "true", only models with the "isAnnotation" property set to true are returned. When  this query parameter is "false", all models except those considered to be annotation models are returned. Any other value of the query parameter results in both annoations as well as non-annotation models being returned.

	// When these are set to true, we also retrieve components/relationships associated with the model.
	Components    bool
	Relationships bool
	Status        string
	// When Trim is true it will only send necessary models data
	// like: component count, relationship count, id and name of model
	Trim bool
}

// Create the filter from map[string]interface{}
func (mf *ModelFilter) Create(m map[string]interface{}) {
	if m == nil {
		return
	}
	mf.Name = m["name"].(string)
}

func countUniqueModels(models []model.ModelDefinition) int {
	set := make(map[string]struct{})
	for _, model := range models {
		key := model.Name + "@" + model.Model.Version
		if _, ok := set[key]; !ok {
			set[key] = struct{}{}
		}
	}
	return len(set)
}
func (mf *ModelFilter) GetById(db *database.Handler) (entity.Entity, error) {
	m := &model.ModelDefinition{}

	// Retrieve the model by ID
	err := db.First(m, "id = ?", mf.Id).Error
	if err != nil {
		return nil, registry.ErrGetById(err, mf.Id)
	}

	// Include components if requested
	if mf.Components {
		var components []component.ComponentDefinition
		componentFinder := db.Model(&component.ComponentDefinition{}).
			Select("component_definition_dbs.id, component_definition_dbs.component, component_definition_dbs.display_name, component_definition_dbs.metadata, component_definition_dbs.schema_version, component_definition_dbs.version").
			Where("component_definition_dbs.model_id = ?", m.ID)
		if err := componentFinder.Scan(&components).Error; err != nil {
			return nil, err
		}
		m.Components = components
	}

	// Include relationships if requested
	if mf.Relationships {
		var relationships []relationship.RelationshipDefinition
		relationshipFinder := db.Model(&relationship.RelationshipDefinition{}).
			Select("relationship_definition_dbs.*").
			Where("relationship_definition_dbs.model_id = ?", m.ID)
		if err := relationshipFinder.Scan(&relationships).Error; err != nil {
			return nil, err
		}
		m.Relationships = relationships
	}

	return m, nil
}

func (mf *ModelFilter) Get(db *database.Handler) ([]entity.Entity, int64, int, error) {

	var modelWithCategories []model.ModelDefinition

	finder := db.Model(&model.ModelDefinition{}).
		Joins("JOIN category_dbs ON model_dbs.category_id = category_dbs.id").
		Joins("JOIN registries ON registries.entity = model_dbs.id").
		Joins("JOIN connections ON connections.id = registries.registrant_id")
	if !mf.Trim {
		finder = finder.Preload("Category").Preload("Registrant")
	}

	// total count before pagination
	var count int64

	// include components and relationships in response body
	var includeComponents, includeRelationships bool

	if mf.Greedy {
		if mf.Id != "" {
			finder = finder.Where("model_dbs.id = ?", mf.Id)
		}
		if mf.Name != "" && mf.DisplayName != "" {
			finder = finder.Where("model_dbs.name LIKE ? OR model_dbs.display_name LIKE ?", "%"+mf.Name+"%", "%"+mf.DisplayName+"%")
		} else if mf.Name != "" {
			finder = finder.Where("model_dbs.name LIKE ?", "%"+mf.Name+"%")
		} else if mf.DisplayName != "" {
			finder = finder.Where("model_dbs.display_name LIKE ?", "%"+mf.DisplayName+"%")
		}
	} else {
		if mf.Name != "" {
			finder = finder.Where("model_dbs.name = ?", mf.Name)
		}
		if mf.DisplayName != "" {
			finder = finder.Where("model_dbs.display_name = ?", mf.DisplayName)
		}
	}
	switch mf.Annotations {
	case "true":
		finder = finder.Where("model_dbs.metadata->>'isAnnotation' = true")
	case "false":
		finder = finder.Where("model_dbs.metadata->>'isAnnotation' = false")
	}
	if mf.Version != "" {
		finder = finder.Where("model_dbs.model->>'version' = ?", mf.Version)
	}
	if mf.Category != "" {
		finder = finder.Where("category_dbs.name = ?", mf.Category)
	}
	if mf.Registrant != "" {
		finder = finder.Where("connections.kind = ?", mf.Registrant)
	}
	if mf.Id != "" {
		finder = finder.Where("model_dbs.id = ?", mf.Id)
	}
	if orderColumn, ok := registry.ResolveOrderColumn(mf.OrderOn, mf.Sort, "model_dbs", modelOrderColumns); ok {
		finder = finder.Order(orderColumn)
	} else {
		finder = finder.Order("display_name")
	}

	if mf.Status != "" {
		finder = finder.Where("model_dbs.status = ?", mf.Status)
	}

	if err := finder.Count(&count).Error; err != nil {
		return nil, 0, 0, err
	}

	if mf.Limit != 0 {
		finder = finder.Limit(mf.Limit)
	}
	if mf.Offset != 0 {
		finder = finder.Offset(mf.Offset)
	}

	includeComponents = mf.Components
	includeRelationships = mf.Relationships

	err := finder.
		Find(&modelWithCategories).Error
	if err != nil {
		return nil, 0, 0, err
	}

	if len(modelWithCategories) == 0 {
		return []entity.Entity{}, count, 0, nil
	}

	modelIDs := uniqueModelIDs(modelWithCategories)

	compCounts, err := countByModelID(db, &component.ComponentDefinition{}, modelIDs)
	if err != nil {
		return nil, 0, 0, err
	}
	relCounts, err := countByModelID(db, &relationship.RelationshipDefinition{}, modelIDs)
	if err != nil {
		return nil, 0, 0, err
	}

	var componentsByModel map[core.Uuid][]component.ComponentDefinition
	if !mf.Trim && includeComponents {
		componentsByModel, err = fetchComponentsByModelID(db, modelIDs)
		if err != nil {
			return nil, 0, 0, err
		}
	}

	var relationshipsByModel map[core.Uuid][]relationship.RelationshipDefinition
	if !mf.Trim && includeRelationships {
		relationshipsByModel, err = fetchRelationshipsByModelID(db, modelIDs)
		if err != nil {
			return nil, 0, 0, err
		}
	}

	defs := make([]entity.Entity, 0, len(modelWithCategories))

	for _, modelDB := range modelWithCategories {
		// resolve for loop scope
		_modelDB := modelDB
		componentCount := compCounts[_modelDB.ID]
		relationshipCount := relCounts[_modelDB.ID]
		_modelDB.ComponentsCount = componentCount
		_modelDB.RelationshipsCount = relationshipCount

		// If Trim is true, only include the id, name, counts and metadata
		if mf.Trim {
			trimmedModel := &model.ModelDefinition{
				ID:                 _modelDB.ID,
				Name:               _modelDB.Name,
				DisplayName:        _modelDB.DisplayName,
				Metadata:           _modelDB.Metadata,
				ComponentsCount:    componentCount,
				RelationshipsCount: relationshipCount,
			}
			defs = append(defs, trimmedModel)
		} else {
			if includeComponents {
				_modelDB.Components = componentsByModel[_modelDB.ID]
			}
			if includeRelationships {
				_modelDB.Relationships = relationshipsByModel[_modelDB.ID]
			}
			defs = append(defs, &_modelDB)
		}
	}
	return defs, count, countUniqueModels(modelWithCategories), nil
}

// modelIDBatchSize caps IN-clause parameters below SQLite's default 999 limit.
const modelIDBatchSize = 500

type modelCountRow struct {
	ModelID core.Uuid `gorm:"column:model_id"`
	Total   int64     `gorm:"column:total"`
}

func uniqueModelIDs(models []model.ModelDefinition) []core.Uuid {
	seen := make(map[core.Uuid]struct{}, len(models))
	ids := make([]core.Uuid, 0, len(models))
	for _, m := range models {
		if _, ok := seen[m.ID]; ok {
			continue
		}
		seen[m.ID] = struct{}{}
		ids = append(ids, m.ID)
	}
	return ids
}

func countByModelID(db *database.Handler, modelType interface{}, modelIDs []core.Uuid) (map[core.Uuid]int, error) {
	counts := make(map[core.Uuid]int, len(modelIDs))
	for start := 0; start < len(modelIDs); start += modelIDBatchSize {
		end := start + modelIDBatchSize
		if end > len(modelIDs) {
			end = len(modelIDs)
		}
		var rows []modelCountRow
		if err := db.Model(modelType).
			Select("model_id, COUNT(*) AS total").
			Where("model_id IN ?", modelIDs[start:end]).
			Group("model_id").
			Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			counts[r.ModelID] = int(r.Total)
		}
	}
	return counts, nil
}

func fetchComponentsByModelID(db *database.Handler, modelIDs []core.Uuid) (map[core.Uuid][]component.ComponentDefinition, error) {
	byModel := make(map[core.Uuid][]component.ComponentDefinition, len(modelIDs))
	for start := 0; start < len(modelIDs); start += modelIDBatchSize {
		end := start + modelIDBatchSize
		if end > len(modelIDs) {
			end = len(modelIDs)
		}
		var batch []component.ComponentDefinition
		if err := db.Model(&component.ComponentDefinition{}).
			Where("component_definition_dbs.model_id IN ?", modelIDs[start:end]).
			Find(&batch).Error; err != nil {
			return nil, err
		}
		for _, c := range batch {
			if c.ModelID == nil {
				continue
			}
			byModel[*c.ModelID] = append(byModel[*c.ModelID], c)
		}
	}
	return byModel, nil
}

func fetchRelationshipsByModelID(db *database.Handler, modelIDs []core.Uuid) (map[core.Uuid][]relationship.RelationshipDefinition, error) {
	byModel := make(map[core.Uuid][]relationship.RelationshipDefinition, len(modelIDs))
	for start := 0; start < len(modelIDs); start += modelIDBatchSize {
		end := start + modelIDBatchSize
		if end > len(modelIDs) {
			end = len(modelIDs)
		}
		var batch []relationship.RelationshipDefinition
		if err := db.Model(&relationship.RelationshipDefinition{}).
			Where("relationship_definition_dbs.model_id IN ?", modelIDs[start:end]).
			Find(&batch).Error; err != nil {
			return nil, err
		}
		for _, r := range batch {
			if r.ModelId == nil {
				continue
			}
			byModel[*r.ModelId] = append(byModel[*r.ModelId], r)
		}
	}
	return byModel, nil
}
