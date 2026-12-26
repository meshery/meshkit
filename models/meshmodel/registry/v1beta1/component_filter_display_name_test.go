package v1beta1

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Get() joins model_dbs, which has its own display_name column, so the greedy
// "kind OR display_name" filter must name the component table's column.
func TestComponentFilterGet_GreedyNameAndDisplayNameIsNotAmbiguous(t *testing.T) {
	db := seedComponentFilterTestDB(t, 3, 16)

	got, total, _, err := (&ComponentFilter{
		Greedy:      true,
		Name:        "Pod0",
		DisplayName: "Pod-1",
	}).Get(db)

	require.NoError(t, err)
	// kind LIKE %Pod0% matches Pod0; display_name LIKE Pod-1% matches Pod-1.
	assert.Equal(t, int64(2), total)
	assert.Len(t, got, 2)
}
