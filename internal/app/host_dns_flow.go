package app

import (
	"fmt"
	"os"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/guesttools"
)

func (a *App) hostDNSConfigLocked() guesttools.HostDNSConfig {
	return guesttools.HostDNSConfig{Mode: a.cfg.HostDNSMode, DoHURL: a.cfg.HostDNSDoHURL}
}

func (a *App) GetHostDNSConfig() guesttools.HostDNSConfig {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hostDNSConfigLocked().WithDefaults()
}

func (a *App) SetHostDNSConfig(cfg guesttools.HostDNSConfig) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := a.setPreference(func(c *config.Config) {
		c.HostDNSMode, c.HostDNSDoHURL = cfg.Mode, cfg.DoHURL
	}); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.guestTools != nil {
		a.guestTools.SetHostDNSConfig(a.hostDNSConfigLocked())
	}
	return nil
}

func (a *App) TestHostDNS(cfg guesttools.HostDNSConfig) (guesttools.HostDNSTestResult, error) {
	if err := cfg.Validate(); err != nil {
		return guesttools.HostDNSTestResult{}, err
	}
	return guesttools.TestHostDNSProxy(a.baseCtx(), cfg, "example.com")
}

type GuestToolsHostDNSStatus struct {
	HostDNSEnabled     bool `json:"host_dns_enabled"`
	HostDNSActive      bool `json:"host_dns_active"`
	HostDNSReported    bool `json:"host_dns_reported"`
	HostDNSConfigStale bool `json:"host_dns_config_stale"`
}

func (a *App) GetGuestToolsHostDNS(name string) (GuestToolsHostDNSStatus, error) {
	epoch := a.vmDeleteEpoch(name)
	d, err := a.getVMDetail(name, epoch)
	if err != nil {
		return GuestToolsHostDNSStatus{}, err
	}
	unlock := a.lockGuestToolsVM(d.Name)
	defer unlock()
	if a.vmDeleteEpoch(d.Name) != epoch {
		return GuestToolsHostDNSStatus{}, os.ErrNotExist
	}
	cfg, _, err := guesttools.ReadVMConfigStrict(d.Directory)
	if err != nil {
		return GuestToolsHostDNSStatus{}, err
	}
	status := GuestToolsHostDNSStatus{HostDNSEnabled: cfg.HostDNSEnabled}
	srv, _, err := a.ensureGuestToolsBridge()
	if err != nil {
		return GuestToolsHostDNSStatus{}, err
	}
	live := srv.Status(d.Name, 45*time.Second)
	status.HostDNSActive = live.HostDNSActive
	status.HostDNSReported = live.HostDNSReported
	status.HostDNSConfigStale = live.HostDNSConfigStale
	return status, nil
}

func (a *App) SetGuestToolsHostDNS(name string, enabled bool) error {
	return a.editGuestConfig(name, func(srv *guesttools.Server, name string) error {
		if !enabled {
			live := srv.Status(name, 45*time.Second)
			if live.HostDNSActive || live.HostDNSConfigStale {
				return fmt.Errorf("remove the Host DNS proxy in macOS before disabling it")
			}
		}
		return nil
	}, func(c *guesttools.VMConfig) { c.HostDNSEnabled = enabled })
}

func (a *App) editGuestConfig(name string, check func(*guesttools.Server, string) error, edit func(*guesttools.VMConfig)) error {
	end, err := a.beginVMStart()
	if err != nil {
		return err
	}
	defer end()
	epoch := a.vmDeleteEpoch(name)
	d, err := a.getVMDetail(name, epoch)
	if err != nil {
		return err
	}
	if d.Directory == "" {
		return fmt.Errorf("VM %s has no directory", name)
	}
	srv, port, err := a.ensureGuestToolsBridge()
	if err != nil {
		return err
	}
	unlock := a.lockGuestToolsVM(d.Name)
	defer unlock()
	if a.vmDeleteEpoch(d.Name) != epoch {
		return os.ErrNotExist
	}
	if err := requireGuestToolsVM(d.Directory); err != nil {
		return err
	}
	if check != nil {
		if err := check(srv, d.Name); err != nil {
			return err
		}
	}
	cfg, err := guesttools.LoadOrCreateVMConfig(d.Directory, d.Name, a.vmSharedDir(d.Name), port)
	if err != nil {
		return err
	}
	edit(&cfg)
	if err := guesttools.SaveVMConfig(d.Directory, cfg); err != nil {
		return err
	}
	if err := a.registerGuestToolsConfig(srv, d.Directory, cfg); err != nil {
		return err
	}
	a.emitStateChanged()
	return nil
}
