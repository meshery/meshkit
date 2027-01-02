package registry

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/uuid"
	"github.com/meshery/meshkit/database"
	models "github.com/meshery/meshkit/models/meshmodel/core/v1beta1"
	"github.com/meshery/meshkit/models/meshmodel/entity"
	core "github.com/meshery/schemas/models/core"
	"github.com/meshery/schemas/models/v1alpha3/relationship"
	"github.com/meshery/schemas/models/v1beta1"
	"github.com/meshery/schemas/models/v1beta1/category"
	connectionv1beta1 "github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	modelv1beta2 "github.com/meshery/schemas/models/v1beta2/model"
	"github.com/meshery/schemas/models/v1beta3"
	"github.com/meshery/schemas/models/v1beta3/component"
	connectionv1beta3 "github.com/meshery/schemas/models/v1beta3/connection"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"gorm.io/gorm/clause"
)

// MeshModelRegistrantData struct defines the body of the POST request that is sent to the capability
// registry (Meshery)
//
// The body contains the
// 1. Host information
// 2. Entity type
// 3. Entity
type MeshModelRegistrantData struct {
	Connection connectionv1beta3.Connection `json:"connection"`
	EntityType entity.EntityType            `json:"entityType"`
	Entity     []byte                       `json:"entity"` //This will be type converted to appropriate entity on server based on passed entity type
}

type EntityCacheValue struct {
	Entities []entity.Entity
	Count    int64
	Unique   int
	err      error
}

// RegistryEntityCache is a thread-safe cache for storing entity query results.
//
// This cache maps entity filters (`entity.Filter`) to their corresponding results (`EntityCacheValue`).
// It uses `sync.Map` for safe concurrent access, making it suitable for multi-goroutine environments.
//
// The caller is responsible for managing the cache's lifecycle, including eviction and expiration if needed.
type RegistryEntityCache struct {
	cache sync.Map
}

func filterKey(f entity.Filter) string {
	// Convert the filter to a unique string representation (adjust as needed)
	return fmt.Sprintf("%v", f)
}

// Get retrieves a cached value
func (c *RegistryEntityCache) Get(f entity.Filter) (EntityCacheValue, bool) {
	value, exists := c.cache.Load(filterKey(f))
	if exists {
		return value.(EntityCacheValue), true
	}
	return EntityCacheValue{}, false
}

// Set stores a value in the cache
func (c *RegistryEntityCache) Set(f entity.Filter, value EntityCacheValue) {
	c.cache.Store(filterKey(f), value)
}

type Registry struct {
	ID           core.Uuid
	RegistrantID core.Uuid
	Entity       core.Uuid
	Type         entity.EntityType
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// RegistryManager instance will expose methods for registry operations & sits between the database level operations and user facing API handlers.
type RegistryManager struct {
	db *database.Handler //This database handler will be used to perform queries inside the database
}

// NewRegistryManager initializes the registry manager by creating appropriate tables.
// Any new entities that are added to the registry should be migrated here into the database
func NewRegistryManager(db *database.Handler) (*RegistryManager, error) {
	if db == nil {
		return nil, fmt.Errorf("nil database handler")
	}
	rm := RegistryManager{
		db: db,
	}
	err := rm.db.AutoMigrate(
		&Registry{},
		&connectionv1beta1.Connection{},
		&component.ComponentDefinition{},
		&relationship.RelationshipDefinition{},
		&connectionv1beta3.ConnectionDefinition{},
		&models.PolicyDefinition{},
		&model.ModelDefinition{},
		&category.CategoryDefinition{},
	)
	if err != nil {
		return nil, err
	}
	return &rm, nil
}
func (rm *RegistryManager) Cleanup() {
	_ = rm.db.Migrator().DropTable(
		&Registry{},
		&connectionv1beta1.Connection{},
		&component.ComponentDefinition{},
		&connectionv1beta3.ConnectionDefinition{},
		&model.ModelDefinition{},
		&category.CategoryDefinition{},
		&relationship.RelationshipDefinition{},
	)
}
func (rm *RegistryManager) RegisterEntity(h connectionv1beta3.Connection, en entity.Entity) (bool, bool, error) {
	// The registrant/host is exposed as a v1beta3 connection, but it is a live
	// connection persisted in the `connections` table (the table joined by
	// GetRegistrants and the component filter). The v1beta3 ConnectionDefinition
	// helpers target `connection_definition_dbs`, require a parent host id, and
	// generate a random id - none of which fit a registrant. We therefore adapt
	// the host to the v1beta1 connection and reuse its idempotent, content-addressed
	// Create so repeated registrations of the same host reuse a single registrant row.
	registrant := RegistrantHostToV1beta1(h)
	registrantID, err := registrant.Create(rm.db)
	if err != nil {
		return true, false, err
	}

	entityID, err := en.Create(rm.db, registrantID)
	if err != nil {
		return false, true, err
	}
	id, err := uuid.NewV4()
	if err != nil {
		return false, false, err
	}
	entry := Registry{
		ID:           id,
		RegistrantID: registrantID,
		Entity:       entityID,
		Type:         en.Type(),
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}
	err = rm.db.Create(&entry).Error
	if err != nil {
		return false, false, err
	}
	return false, false, nil
}

// UpdateEntityStatus updates the ignore status of an entity based on the provided parameters.
// By default during models generation ignore is set to false
func (rm *RegistryManager) UpdateEntityStatus(ID string, status string, entityType string) error {
	// Convert string UUID to google UUID
	entityID, err := uuid.FromString(ID)
	if err != nil {
		return err
	}
	switch entityType {
	case "models":
		model := model.ModelDefinition{ID: entityID}
		err := model.UpdateStatus(rm.db, entity.EntityStatus(status))
		if err != nil {
			return err
		}
		return nil
	default:
		return nil
	}
}

func (rm *RegistryManager) GetRegistrant(e entity.Entity) connectionv1beta3.Connection {
	eID := e.GetID()
	var reg Registry
	_ = rm.db.Where("entity = ?", eID).Find(&reg).Error
	// Registrants live in the `connections` table as v1beta1 connections; read them
	// there and adapt to the v1beta3 connection type now exposed by the registry API.
	var h connectionv1beta1.Connection
	_ = rm.db.Where("id = ?", reg.RegistrantID).Find(&h).Error
	return RegistrantHostToV1beta3(h)
}

// RegistrantHostToV1beta3 adapts the schema-fixed v1beta1 registrant/host
// connection (e.g. model.ModelDefinition.Registrant) to the v1beta3 connection
// type now exposed by the registry API. Every field backed by the
// `connections` table is carried over, timestamps and organization included,
// so a registrant read from the database keeps them. Consumers (e.g. Meshery) that hold a
// v1beta1 registrant should use this helper to build the v1beta3 host passed to
// RegisterEntity.
func RegistrantHostToV1beta3(c connectionv1beta1.Connection) connectionv1beta3.Connection {
	return connectionv1beta3.Connection{
		ID:             c.ID,
		Name:           c.Name,
		CredentialID:   c.CredentialID,
		ConnectionType: c.Type,
		SubType:        c.SubType,
		Kind:           c.Kind,
		Metadata:       c.Metadata,
		Status:         connectionv1beta3.ConnectionStatus(c.Status),
		Owner:          c.UserID,
		CreatedAt:      c.CreatedAt,
		UpdatedAt:      c.UpdatedAt,
		DeletedAt:      c.DeletedAt,
		SchemaVersion:  c.SchemaVersion,
		OrganizationID: organizationID(c.OrganizationID),
	}
}

// organizationID dereferences the optional v1beta1 organization id; the v1beta3
// connection holds it by value, so a missing one becomes the zero UUID.
func organizationID(id *uuid.UUID) uuid.UUID {
	if id == nil {
		return uuid.Nil
	}
	return *id
}

// ModelDefinitionToV1beta2 adapts the v1beta1 model persisted in the
// `model_dbs` table (and decoded from model packages) to the v1beta2 model
// that v1beta3 ComponentDefinition.Model now embeds. Apart from the camelCase
// wire format, the two structs differ only in Registrant, which is adapted
// with RegistrantHostToV1beta3; every other field carries over as is, except
// SchemaVersion, which names the v1beta2 model (v1beta3.ModelSchemaVersion) so
// the label matches the camelCase body. The model's ID does not depend on its
// schema version (meshery/schemas#1455), so the v1beta2 model resolves to the
// same model_dbs row as the v1beta1 model it came from. Metadata is converted
// in place, so the returned model shares it with m.
func ModelDefinitionToV1beta2(m model.ModelDefinition) *modelv1beta2.ModelDefinition {
	return &modelv1beta2.ModelDefinition{
		ID:                 m.ID,
		SchemaVersion:      v1beta3.ModelSchemaVersion,
		Version:            m.Version,
		Name:               m.Name,
		DisplayName:        m.DisplayName,
		Description:        m.Description,
		Status:             modelv1beta2.ModelDefinitionStatus(m.Status),
		CategoryId:         m.CategoryId,
		Registrant:         RegistrantHostToV1beta3(m.Registrant),
		RegistrantId:       m.RegistrantId,
		Category:           m.Category,
		SubCategory:        m.SubCategory,
		Metadata:           (*modelv1beta2.ModelDefinition_Metadata)(m.Metadata),
		Model:              modelv1beta2.Model(m.Model),
		ComponentsCount:    m.ComponentsCount,
		RelationshipsCount: m.RelationshipsCount,
		CreatedAt:          m.CreatedAt,
		UpdatedAt:          m.UpdatedAt,
		Components:         m.Components,
		Relationships:      m.Relationships,
	}
}

// ModelDefinitionToV1beta1 is the inverse of ModelDefinitionToV1beta2, for
// callers that still hold v1beta1 models, such as Meshery's v1beta1 design
// bridge. SchemaVersion names the v1beta1 model again. The registrant is
// adapted with RegistrantHostToV1beta1 plus the timestamps and organization
// that RegistrantHostToV1beta3 carries. A registrant labelled
// v1beta3.ConnectionSchemaVersion is relabelled v1beta1.ConnectionSchemaVersion,
// since it is now a v1beta1 connection; any other label, including the empty
// one of a registrant read from the database, is kept, because
// Connection.GenerateID hashes it. A v1beta1 model therefore survives the round
// trip, with two exceptions on its registrant. An organization pointing at
// uuid.Nil comes back as nil, because v1beta3 holds it by value and can't tell
// the two apart. Environments, which is not a `connections` column, is not
// carried. Metadata is converted in place, so the returned model shares it with m.
func ModelDefinitionToV1beta1(m modelv1beta2.ModelDefinition) *model.ModelDefinition {
	registrant := RegistrantHostToV1beta1(m.Registrant)
	registrant.CreatedAt = m.Registrant.CreatedAt
	registrant.UpdatedAt = m.Registrant.UpdatedAt
	registrant.DeletedAt = m.Registrant.DeletedAt
	if m.Registrant.OrganizationID != uuid.Nil {
		orgID := m.Registrant.OrganizationID
		registrant.OrganizationID = &orgID
	}
	if registrant.SchemaVersion == v1beta3.ConnectionSchemaVersion {
		registrant.SchemaVersion = v1beta1.ConnectionSchemaVersion
	}
	return &model.ModelDefinition{
		ID:                 m.ID,
		SchemaVersion:      v1beta1.ModelSchemaVersion,
		Version:            m.Version,
		Name:               m.Name,
		DisplayName:        m.DisplayName,
		Description:        m.Description,
		Status:             model.ModelDefinitionStatus(m.Status),
		CategoryId:         m.CategoryId,
		Registrant:         registrant,
		RegistrantId:       m.RegistrantId,
		Category:           m.Category,
		SubCategory:        m.SubCategory,
		Metadata:           (*model.ModelDefinition_Metadata)(m.Metadata),
		Model:              model.Model(m.Model),
		ComponentsCount:    m.ComponentsCount,
		RelationshipsCount: m.RelationshipsCount,
		CreatedAt:          m.CreatedAt,
		UpdatedAt:          m.UpdatedAt,
		Components:         m.Components,
		Relationships:      m.Relationships,
	}
}

// RegistrantHostToV1beta1 is the inverse of RegistrantHostToV1beta3. It maps a
// v1beta3 registrant/host back to the v1beta1 connection persisted in the
// `connections` table so the existing idempotent Create path can be reused.
func RegistrantHostToV1beta1(h connectionv1beta3.Connection) connectionv1beta1.Connection {
	return connectionv1beta1.Connection{
		ID:            h.ID,
		Name:          h.Name,
		CredentialID:  h.CredentialID,
		Type:          h.ConnectionType,
		SubType:       h.SubType,
		Kind:          h.Kind,
		Metadata:      h.Metadata,
		Status:        connectionv1beta1.ConnectionStatus(h.Status),
		UserID:        h.Owner,
		SchemaVersion: h.SchemaVersion,
	}
}

// GetRegistrants returns paginated registrant connections and the filtered total count.
func (rm *RegistryManager) GetRegistrants(f *models.HostFilter) ([]models.MeshModelHostsWithEntitySummary, int64, error) {
	if rm == nil || rm.db == nil {
		return nil, 0, fmt.Errorf("registry manager database is nil")
	}
	if f == nil {
		f = &models.HostFilter{}
	}

	var result []models.MesheryHostSummaryDB
	var registrantCount int64
	db := rm.db

	baseQuery := db.Table("connections c").
		Select("c.*, " +
			"COUNT(CASE WHEN r.type = 'component' THEN 1 END) AS components, " +
			"COUNT(CASE WHEN r.type = 'model' THEN 1 END) AS models, " +
			"COUNT(CASE WHEN r.type = 'relationship' THEN 1 END) AS relationships, " +
			"COUNT(CASE WHEN r.type = 'policy' THEN 1 END) AS policies").
		Joins("LEFT JOIN registries r ON c.id = r.registrant_id").
		Group("c.id").
		Having("COUNT(CASE WHEN r.type = 'model' THEN 1 END) > 0")

	if f.DisplayName != "" {
		baseQuery = baseQuery.Where("c.kind LIKE ?", "%"+f.DisplayName+"%")
	}

	if err := db.Table("(?) AS registrants", baseQuery).Count(&registrantCount).Error; err != nil {
		return nil, 0, err
	}

	query := baseQuery
	if f.OrderOn != "" {
		if f.Sort == "desc" {
			query = query.Order(clause.OrderByColumn{Column: clause.Column{Name: f.OrderOn}, Desc: true})
		} else {
			query = query.Order(f.OrderOn)
		}
	} else {
		query = query.Order("c.kind")
	}

	if f.Offset > 0 {
		query = query.Offset(f.Offset)
	}
	if f.Limit != 0 {
		query = query.Limit(f.Limit)
	}

	if err := query.Scan(&result).Error; err != nil {
		return nil, 0, err
	}

	response := make([]models.MeshModelHostsWithEntitySummary, 0, len(result))
	for _, r := range result {
		res := models.MeshModelHostsWithEntitySummary{
			Connection: r.Connection,
			Summary: models.EntitySummary{
				Models:        r.Models,
				Components:    r.Components,
				Relationships: r.Relationships,
				Policies:      r.Policies,
			},
		}
		response = append(response, res)
	}

	return response, registrantCount, nil
}

func (rm *RegistryManager) GetEntities(f entity.Filter) ([]entity.Entity, int64, int, error) {
	return f.Get(rm.db)
}

// GetEntitiesMemoized retrieves entities based on the provided filter `f`, using a concurrent-safe cache to optimize performance.
//
// ## Cache Behavior:
//   - **Cache Hit**: If the requested entities are found in the `cache`, the function returns the cached result immediately, avoiding a redundant query.
//   - **Cache Miss**: If the requested entities are *not* found in the cache, the function fetches them from the registry using `rm.GetEntities(f)`,
//     stores the result in the `cache`, and returns the newly retrieved entities.
//
// ## Concurrency and Thread Safety:
// - The `cache` is implemented using `sync.Map`, ensuring **safe concurrent access** across multiple goroutines.
// - `sync.Map` is optimized for scenarios where **reads significantly outnumber writes**, making it well-suited for caching use cases.
//
// ## Ownership and Responsibility:
//   - **RegistryManager (`rm`)**: Owns the logic for retrieving entities from the source when a cache miss occurs.
//   - **Caller Ownership of Cache**: The caller is responsible for providing and managing the `cache` instance.
//     This function does *not* handle cache eviction, expiration, or memory constraints—those concerns must be managed externally.
//
// ## Parameters:
// - `f entity.Filter`: The filter criteria used to retrieve entities.
// - `cache *RegistryEntityCache`: A pointer to a concurrent-safe cache (`sync.Map`) that stores previously retrieved entity results.
//
// ## Returns:
// - `[]entity.Entity`: The list of retrieved entities (either from cache or freshly fetched).
// - `int64`: The total count of entities matching the filter.
// - `int`: The number of unique entities found.
// - `error`: An error if the retrieval operation fails.
func (rm *RegistryManager) GetEntitiesMemoized(f entity.Filter, cache *RegistryEntityCache) ([]entity.Entity, int64, int, error) {

	// Attempt to retrieve from cache
	if cachedEntities, exists := cache.Get(f); exists && len(cachedEntities.Entities) > 0 {
		return cachedEntities.Entities, cachedEntities.Count, cachedEntities.Unique, cachedEntities.err
	}

	// Fetch from source if cache miss
	entities, count, unique, err := rm.GetEntities(f)

	// Store result in cache
	cache.Set(f, EntityCacheValue{
		Entities: entities,
		Count:    count,
		Unique:   unique,
		err:      err,
	})

	return entities, count, unique, err
}

func HostnameToPascalCase(input string) string {
	parts := strings.Split(input, ".")
	caser := cases.Title(language.English)
	for i, part := range parts {
		parts[i] = caser.String(part)
	}

	pascalCaseHostname := strings.Join(parts, " ")

	return pascalCaseHostname
}
