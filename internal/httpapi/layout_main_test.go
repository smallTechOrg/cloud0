package httpapi

import (
	"os"
	"testing"

	"github.com/smallTechOrg/cloud0/internal/costtable"
	"github.com/smallTechOrg/cloud0/internal/zer0"
)

// TestMain installs the original sheet layout: most tests in this package
// assert on its fixed column keys. The dynamic default has its own tests,
// which install it explicitly.
func TestMain(m *testing.M) {
	costtable.SetLayout(costtable.MustParseLayout(costtable.SheetColumns, costtable.SheetVendors))
	// Handlers built without Zer0 sign-in let these tests in as an admin;
	// the gate itself is tested with real Zer0 sessions (gate_test.go).
	testPrincipal = &principal{Method: "test", Sub: "test", Role: zer0.RoleAdmin}
	os.Exit(m.Run())
}
