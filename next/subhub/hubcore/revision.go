package hubcore

// Revision is the commit this Hub was built from, or "unknown". Builds set it with
//
//	-ldflags "-X github.com/Sub2API-Devs/sup2api/next/subhub/hubcore.Revision=<commit>"
var Revision string

func init() {
	// Not an initial value: a build may also pass an empty one.
	if Revision == "" {
		Revision = "unknown"
	}
}
