package driver

import (
	"fmt"
	"strings"

	contract "github.com/Nwflower/reims-go/internal/contracts/driver"
)

type VMRef = contract.VMRef

func NewVMRef(driverID, name string) VMRef { return contract.NewVMRef(driverID, name) }
func ParseVMRef(key string) (VMRef, bool)  { return contract.ParseVMRef(key) }
func NormalizeVMKey(key string) string     { return contract.NormalizeVMKey(key) }

func (v VMInfo) Ref() VMRef { return NewVMRef(v.DriverID, v.Name) }

func foldedRefKey(driverID, name string) string {
	return strings.ToLower(NewVMRef(driverID, name).Key())
}

// AmbiguousVMError requires the caller to select a driver explicitly.
type AmbiguousVMError struct {
	Name      string
	DriverIDs []string
}

func (e *AmbiguousVMError) Error() string {
	return fmt.Sprintf("VM %q is ambiguous across drivers %s; specify a driver", e.Name, strings.Join(e.DriverIDs, ", "))
}
