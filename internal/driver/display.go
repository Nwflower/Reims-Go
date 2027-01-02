package driver

// DisplayDrivers resolves both optional display interfaces through the standard
// capability gates, including the explicit declaration requirement for sidecars.
func (rt *Router) DisplayDrivers(id string) (NativeDisplayDriver, WindowDriver, error) {
	drv, err := rt.DriverByID(id)
	if err != nil {
		return nil, nil, err
	}
	nd, _ := NativeDisplayDriverOf(drv)
	wd, _ := WindowDriverOf(drv)
	return nd, wd, nil
}

// DisplayIdentity exposes just the instance fields used to route display actions.
func (v VMInfo) DisplayIdentity() (driverID, name, state string, capabilities []string) {
	return v.DriverID, v.Name, v.State, v.Capabilities
}
