package cel_test

import (
	"context"
	"fmt"

	"github.com/meshery/meshkit/schema/cel"
)

// containerSchema is a cut-down component schema whose CRD declares a CEL
// rule that forbids privileged containers, the kind of baseline check a
// design (hand-written or generated) should pass before it is deployed.
const containerSchema = `{
	"type": "object",
	"properties": {
		"spec": {
			"type": "object",
			"properties": {
				"securityContext": {
					"type": "object",
					"properties": {
						"privileged": {"type": "boolean"}
					},
					"x-kubernetes-validations": [
						{
							"rule": "!has(self.privileged) || self.privileged == false",
							"message": "privileged containers are not allowed"
						}
					]
				}
			}
		}
	}
}`

// ExampleValidate checks a component configuration against the CEL rules in
// its schema. A violated rule comes back as a warning with a JSON pointer to
// the value it is declared on; the caller decides whether to block on it.
// Validate only evaluates the rules the schema declares, so a configuration
// with no warnings is not shown to be safe in general.
func ExampleValidate() {
	config := map[string]interface{}{
		"spec": map[string]interface{}{
			"securityContext": map[string]interface{}{"privileged": true},
		},
	}
	res, err := cel.Validate(context.Background(), []byte(containerSchema), config)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	for _, w := range res.Warnings {
		fmt.Println(w)
	}
	fmt.Println("not evaluated:", res.NotEvaluated)
	// Output:
	// /spec/securityContext: privileged containers are not allowed
	// not evaluated: 0
}
