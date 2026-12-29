package github

import (
	"os"
	"testing"

	"github.com/meshery/meshkit/utils"
)

var productionDownloadURLFile func(string, string) error

// TestMain lets the package tests keep serving fixtures from local httptest
// servers. The guarded download refuses loopback addresses, which is checked
// separately by TestURLGetContentRefusesLoopbackSource.
func TestMain(m *testing.M) {
	productionDownloadURLFile = downloadURLFile
	downloadURLFile = utils.DownloadFile
	os.Exit(m.Run())
}
