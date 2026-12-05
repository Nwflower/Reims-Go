package archtest

import (
	"strings"
	"testing"
)

// externalDriverIDs are guest drivers that live in separate plugin
// repositories. The host reaches them only through the generic driver
// contract, so no host source file may name one.
var externalDriverIDs = []string{
	"reims.driver.wsl",
	"reims.driver.hyperv-linux",
	"reims.driver.hyperv-windows",
	"reims.driver.sandbox",
	"reims.driver.avd",
}

func TestHostCodeNamesNoExternalDriver(t *testing.T) {
	for _, s := range sources(t) {
		if s.isTest() {
			continue
		}
		for _, id := range externalDriverIDs {
			if strings.Contains(s.raw, id) {
				t.Errorf("%s names the external driver %q: host code must stay driver-agnostic", s.rel, id)
			}
		}
	}
}
