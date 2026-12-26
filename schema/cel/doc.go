// Package cel evaluates the CEL validation rules (x-kubernetes-validations)
// that Kubernetes CRDs declare in their OpenAPI v3 schemas, using the
// Kubernetes API server's own CRD validator and cost limits.
//
// Meshery component schemas are generated from CRDs, so a component's
// configuration can be checked against the same rules the cluster enforces
// before it is deployed. A violated rule is reported as a Warning, not an
// error: callers decide whether to block on it.
package cel
