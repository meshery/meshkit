package registration

import (
	"fmt"

	"github.com/meshery/meshkit/models/meshmodel/core/v1beta1"
	"github.com/meshery/meshkit/models/meshmodel/entity"
	meshmodel "github.com/meshery/meshkit/models/meshmodel/registry"
	"github.com/meshery/schemas/models/v1alpha3/relationship"
	"github.com/meshery/schemas/models/v1beta1/connection"
	"github.com/meshery/schemas/models/v1beta1/model"
	"github.com/meshery/schemas/models/v1beta3/component"
	connectionv1beta3 "github.com/meshery/schemas/models/v1beta3/connection"
)

// PackagingUnit is the representation of the atomic unit that can be registered into the capabilities registry
type PackagingUnit struct {
	Model         model.ModelDefinition
	Components    []component.ComponentDefinition
	Relationships []relationship.RelationshipDefinition
	Connections   []connectionv1beta3.ConnectionDefinition
	_             []v1beta1.PolicyDefinition
}

type RegistrationHelper struct {
	regManager  *meshmodel.RegistryManager
	regErrStore RegistrationErrorStore
	svgBaseDir  string
	PkgUnits    []PackagingUnit // Store successfully registered packagingUnits
}

func NewRegistrationHelper(svgBaseDir string, regm *meshmodel.RegistryManager, regErrStore RegistrationErrorStore) RegistrationHelper {
	return RegistrationHelper{svgBaseDir: svgBaseDir, regManager: regm, regErrStore: regErrStore, PkgUnits: []PackagingUnit{}}
}

/*
Register will accept a RegisterableEntity (dir, tar or oci for now).
*/
func (rh *RegistrationHelper) Register(entity RegisterableEntity) {
	// get the packaging units
	pu, err := entity.PkgUnit(rh.regErrStore)
	if err != nil {
		// given input is not a valid model, or could not walk the directory
		return
	}
	rh.register(pu)
}

/*
register will return an error if it is not able to register the `model`.
If there are errors when registering other entities, they are handled properly but does not stop the registration process.
*/
func (rh *RegistrationHelper) register(pkg PackagingUnit) {
	if len(pkg.Components) == 0 && len(pkg.Relationships) == 0 {
		//silently exit if the model does not conatin any components or relationships
		return
	}
	ignored := model.ModelDefinitionStatusIgnored
	// 1. Register the model
	model := pkg.Model
	modelstatus := model.Status
	if modelstatus == ignored {
		return
	}
	// Don't register anything else if registrant is not there
	if model.Registrant.Kind == "" {
		err := ErrMissingRegistrant(model.Name)
		rh.regErrStore.InsertEntityRegError(model.Registrant.Kind, "", entity.Model, model.Name, err)
		return
	}

	if model.Metadata != nil {
		svgComplete := ""
		if model.Metadata.SvgComplete != nil {
			svgComplete = *model.Metadata.SvgComplete
		}

		var svgCompletePath string

		// Write SVG for models
		model.Metadata.SvgColor, model.Metadata.SvgWhite, svgCompletePath = WriteAndReplaceSVGWithFileSystemPath(
			model.Metadata.SvgColor,
			model.Metadata.SvgWhite,
			svgComplete,
			rh.svgBaseDir,
			model.Name,
			model.Name,
			true,
		)
		if svgCompletePath != "" {
			model.Metadata.SvgComplete = &svgCompletePath
		}
	}

	model.Registrant.Status = connection.ConnectionStatusRegistered
	// ModelDefinition.Registrant is a schema-fixed v1beta1 connection, while the
	// registry now expects a v1beta3 host. Adapt it once and reuse for every entity
	// registered under this model so they all attach to the same registrant.
	host := meshmodel.RegistrantHostToV1beta3(model.Registrant)
	_, _, err := rh.regManager.RegisterEntity(host, &model)

	// If model cannot be registered, don't register anything else
	if err != nil {
		err = ErrRegisterEntity(err, string(model.Type()), model.DisplayName)
		rh.regErrStore.InsertEntityRegError(model.Registrant.Kind, "", entity.Model, model.Name, err)
		return
	}

	hostname := model.Registrant.Kind

	// Prepare slices to hold successfully registered components and relationships
	var registeredComponents []component.ComponentDefinition
	var registeredRelationships []relationship.RelationshipDefinition
	// Components embed the v1beta2 model; adapt the v1beta1 package model once
	// and share it across every component registered under it.
	compModel := meshmodel.ModelDefinitionToV1beta2(model)
	// 2. Register components
	for _, comp := range pkg.Components {
		if comp.Status == nil {
			err := ErrRegisterEntity(fmt.Errorf("component definition has no status"), string(comp.Type()), comp.DisplayName)
			rh.regErrStore.InsertEntityRegError(hostname, model.DisplayName, entity.ComponentDefinition, comp.DisplayName, err)
			continue
		}
		status := *comp.Status
		if status == component.Ignored {
			continue
		}

		comp.Model = compModel

		if comp.Styles != nil {
			// Write SVG for components
			comp.Styles.SvgColor, comp.Styles.SvgWhite, comp.Styles.SvgComplete = WriteAndReplaceSVGWithFileSystemPath(
				comp.Styles.SvgColor,
				comp.Styles.SvgWhite,
				comp.Styles.SvgComplete,
				rh.svgBaseDir,
				comp.Model.Name,
				comp.Component.Kind,
				false,
			)
		}

		_, _, err := rh.regManager.RegisterEntity(host, &comp)
		if err != nil {
			err = ErrRegisterEntity(err, string(comp.Type()), comp.DisplayName)
			rh.regErrStore.InsertEntityRegError(hostname, model.DisplayName, entity.ComponentDefinition, comp.DisplayName, err)
		} else {
			// Successful registration, add to successfulComponents
			registeredComponents = append(registeredComponents, comp)
		}
	}

	// 3. Register relationships
	for _, rel := range pkg.Relationships {
		rel.Model = model.ToReference()
		rel.ModelId = &model.ID
		_, _, err := rh.regManager.RegisterEntity(host, &rel)
		if err != nil {
			err = ErrRegisterEntity(err, string(rel.Type()), string(rel.Kind))
			rh.regErrStore.InsertEntityRegError(hostname, model.DisplayName, entity.RelationshipDefinition, rel.ID.String(), err)
		} else {
			// Successful registration, add to successfulRelationships
			registeredRelationships = append(registeredRelationships, rel)
		}
	}

	// 4. Register connection definitions
	var registeredConnections []connectionv1beta3.ConnectionDefinition
	for _, conn := range pkg.Connections {
		ref := model.ToReference()
		conn.ModelReference = &ref
		_, _, err := rh.regManager.RegisterEntity(host, &conn)
		if err != nil {
			err = ErrRegisterEntity(err, string(conn.Type()), conn.Name)
			rh.regErrStore.InsertEntityRegError(hostname, model.DisplayName, entity.ConnectionDefinition, conn.Name, err)
		} else {
			// Successful registration, add to successfulConnections
			registeredConnections = append(registeredConnections, conn)
		}
	}

	// Update pkg with only successfully registered components, relationships, and connections
	pkg.Components = registeredComponents
	pkg.Relationships = registeredRelationships
	pkg.Connections = registeredConnections
	pkg.Model = model
	// Store the successfully registered PackagingUnit
	rh.PkgUnits = append(rh.PkgUnits, pkg)
}
