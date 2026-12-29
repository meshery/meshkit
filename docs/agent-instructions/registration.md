# MeshModel Registration Pipeline

Read this before touching `models/registration/` or `models/meshmodel/registry/`.

## Shape of the pipeline

- `models/registration/` ingests model packages and assembles a `PackagingUnit`: exactly
  one `model.ModelDefinition` plus any number of components, relationships, and
  connections associated with it.
- A `RegistrationHelper` (constructed with an SVG base directory, a `RegistryManager`,
  and a `RegistrationErrorStore`) drives `Register(entity)` for each
  `RegisterableEntity` - currently directory (`dir.go`), tar (`tar.go`), and OCI
  (`oci.go`) sources.
- `models/meshmodel/registry/` persists registrants, models, components, and
  relationships through GORM-backed helpers (`RegistryManager`), with versioned entity
  handling under `registry/v1alpha3` and `registry/v1beta1`.

## Rules

- **One model definition per imported package/directory.** Registration assumes an
  imported package/directory contains exactly one model definition and then any number
  of components/relationships associated with it.
- Entity types come from `github.com/meshery/schemas` (`model`, `component`,
  `relationship`, `connection` definitions). MeshKit is NOT the schema source of truth;
  never redeclare schema types locally - focus on how MeshKit loads, normalizes,
  registers, and persists those entities.

## Model versions: stored v1beta1, embedded v1beta2

Models are decoded from packages and stored in `model_dbs` as the v1beta1
`model.ModelDefinition`. A v1beta3 component embeds the v1beta2 model
(`ComponentDefinition.Model`, meshery/schemas#1375), whose registrant is a
v1beta3 connection. Convert with `registry.ModelDefinitionToV1beta2`, which
uses `RegistrantHostToV1beta3` for the registrant and labels the result
`models.meshery.io/v1beta2`; never assign a v1beta1 model to a component.

Both representations resolve to the same `model_dbs` row because the model ID
is derived from the model's identity (name, model version, registrant kind and
host), not from its schema version or JSON shape (meshery/schemas#1455). That
is what keeps a component's `ComponentDefinition.Create`, which creates its
embedded model, from inserting a second model row.
`TestRegisterStoresOneModelRowForModelAndComponents` in `models/registration`
holds that invariant; it fails against any schemas release without #1455.

## Permissive-input behaviors (intentional, preserve them)

Registration code is intentionally permissive on input shape:

- Directory import recursively unwraps nested zip/tar/OCI content.
- YAML is normalized to JSON before entity detection and unmarshal.
- Registration accepts both legacy and canonical schema-version strings for models,
  components, and relationships where compatibility is required. Regression coverage
  exists, e.g.
  `go test ./models/registration -run TestGetEntityAcceptsV1Beta2RelationshipSchemaVersion -count=1`.

Do not tighten these behaviors without coordinating with every downstream importer
(Meshery Server model import, mesheryctl, generators).

## Component CSV ingestion

`ComponentCSVHelper.ParseComponentsSheet` returns CSV parsing and read failures,
including failures after the file opens. Rows read before a failure can already
be present in `Components`, so callers must check the returned error before
using that data to update the registry. Successful completion includes every
selected row, including the final row when filtering by model.

## Model CSV ingestion

`ModelCSVHelper.ParseModelsSheet` returns CSV parsing and read failures,
including failures after the file opens. Rows read before a failure can already
be present in `Models`, so callers must check the returned error before
using that data to update the registry. Successful completion includes every
selected row, including the final row when filtering by model.

## Relationship CSV ingestion

Registry generation through `InvokeGenerationFromSheetWithOptions` (including
the `InvokeGenerationFromSheet` wrapper) skips relationship parsing, generation,
and source updates when both the local relationship CSV path and spreadsheet ID
are empty. Model and component generation still proceeds. A supplied local
relationship CSV takes precedence; otherwise, a supplied spreadsheet ID retains
relationship-sheet processing. The local CSV cases are covered by
`TestInvokeGenerationFromLocalCSVs` in `registry/model_generation_test.go`.

`ProcessRelationships` checks every selector kind against the component kinds
already generated for the model the selector names, read from
`<output>/<model>/<version>/<definition version>/components/*.json`
(`CanonicalizeSelectorKinds`, `registry/selector_kinds.go`). An exact match is
kept. A kind that differs only by case from exactly one registered kind, such
as `Api` for `API`, is rewritten to that kind and logged, so a casing typo in
the sheet cannot be written through again on every sync (meshery/meshery#25107).
It never guesses: a kind that matches no registered kind, or more than one
ignoring case, is written as the sheet has it and reported as
`ErrUnresolvedSelectorKind` in the sync output. Selector items with no kind, the
`*` kind, no model, the `*` model, or a model with no generated components are
not checked. Neither are those of a model with a component definition, or a
directory holding them, that cannot be read or decoded, since its kinds are
incomplete; that failure is logged. Each row is reported once, however many model
versions it applies to. Coverage is in `registry/selector_kinds_test.go`,
including the 16 rows reported in that issue.

## Per-model timeout

`GenerationOptions.ModelTimeout` bounds how long `InvokeGenerationFromSheetWithOptions`
waits for each model. Fetching a package (`GetPackage` / `GenerateComponents`) takes
no context and cannot be interrupted, so a model that times out during the fetch is
reported with `ErrModelTimeout` and its goroutine is left behind. A `modelWriteGate`
(`registry/write_gate.go`) guarantees that goroutine never writes: when the fetch
eventually returns, it finds the gate abandoned and exits without creating the
model's directory or sending to the spreadsheet channel. If the timeout fires after
writing has started, the function waits for the local writes to finish and reports
the model by its actual result, so a model is never left half-written. Either way,
nothing is written to the output path after the function returns, which
`ProcessRelationships` and downstream callers such as `mesheryctl registry generate`
rely on. Core (`meshery`) registrant models are built from the local sheet and are
gated as a single write phase. Covered by `registry/write_gate_test.go`; the
timeout-during-write case is in `registry/write_gate_fifo_test.go`, which blocks
the write on a FIFO and so runs on Linux and macOS only.

`RelationshipCSVHelper.ParseRelationshipsSheet` returns CSV parsing and read failures,
including failures after the file opens. Rows read before a failure can already
be present in `Relationships`, so callers must check the returned error before
using that data to update the registry. Successful completion includes every
selected row, including the final row when filtering by model.

## SVG mutation caveat

Registration mutates asset references as part of ingestion: model and component SVG
fields (color/white/complete SVGs) are written to the filesystem under the configured
SVG base directory and the in-memory fields are replaced with file paths before
persistence through `RegistryManager` (see `models/registration/svg_helper.go`). Code
that inspects a `PackagingUnit` after registration sees file paths, not inline SVG
content. Keep this in mind when adding fields that carry embedded assets.
