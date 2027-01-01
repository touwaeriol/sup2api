package hubcore_test

import (
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// Tests are built without -X.
func TestRevisionOfABuildWithoutOne(t *testing.T) {
	if hubcore.Revision != "unknown" {
		t.Errorf("Revision = %q", hubcore.Revision)
	}
}
