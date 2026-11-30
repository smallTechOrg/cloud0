package monclient

import (
	"os"
	"strings"
	"testing"

	"google.golang.org/api/option"

	"github.com/smallTechOrg/cloud0/internal/testenv"
)

// envTestWriterKey names a key file for the opt-in real-GCP write tests of
// this package. The server itself never writes alerting config to GCP.
const envTestWriterKey = "CLOUD0_TEST_ALERTS_WRITER_KEY"

// testWriterCreds returns creds whose reader and writer both use that key,
// skipping the test when it is unset.
func testWriterCreds(t *testing.T) Creds {
	t.Helper()
	testenv.LoadDotEnv(t)
	p := strings.TrimSpace(os.Getenv(envTestWriterKey))
	if p == "" {
		t.Skip(envTestWriterKey + " not set — real GCP write tests are opt-in")
	}
	o := []option.ClientOption{option.WithCredentialsFile(p)}
	return Creds{Reader: o, Writer: o}
}
