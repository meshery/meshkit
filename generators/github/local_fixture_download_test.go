package github

import (
	"os"
	"testing"

	"github.com/meshery/meshkit/utils"
)

// TestMain lets the package tests keep serving fixtures from local httptest
// servers. The guarded download refuses loopback addresses, which is checked
// separately by TestURLGetContentRefusesLoopbackSource.
func TestMain(m *testing.M) {
	downloadURLFile = utils.DownloadFile
	os.Exit(m.Run())
}
