package distro

import (
	"io"
	"os"
	"strings"
)

// These format and route names are also used by androiddriver for rejection messages.
const (
	AndroidMediaISO          = "iso"
	AndroidMediaPayloadBin   = "payload-bin"
	AndroidMediaOTAZip       = "ota-zip"
	AndroidMediaEncryptedOEM = "encrypted-oem"
	AndroidMediaFastbootTGZ  = "fastboot-tgz"
	AndroidRouteX86ISO       = "x86_64-iso"
	AndroidRouteOEMPackage   = "oem-package"
)

type AndroidMediaReport struct {
	Format           string
	RecommendedRoute string
	Supported        bool
}

type AndroidMediaInspector struct{}

// Inspect checks the ISO-9660 primary volume descriptor. Recognize the payload
// signature only to preserve the driver's unsupported-architecture diagnostic.
func (AndroidMediaInspector) Inspect(path string) (AndroidMediaReport, error) {
	f, err := os.Open(strings.TrimSpace(path))
	if err != nil {
		return AndroidMediaReport{}, err
	}
	defer f.Close()

	var magic [4]byte
	if _, err := f.ReadAt(magic[:], 0); err != nil && err != io.EOF {
		return AndroidMediaReport{}, err
	}
	if string(magic[:]) == "CrAU" {
		return AndroidMediaReport{Format: AndroidMediaPayloadBin}, nil
	}

	var pvd [72]byte
	if _, err := f.ReadAt(pvd[:], 0x8000); err != nil && err != io.EOF {
		return AndroidMediaReport{}, err
	} else if err == nil && pvd[0] == 1 && string(pvd[1:6]) == "CD001" {
		return AndroidMediaReport{Format: AndroidMediaISO, RecommendedRoute: AndroidRouteX86ISO, Supported: true}, nil
	}
	return AndroidMediaReport{Format: "unknown"}, nil
}
