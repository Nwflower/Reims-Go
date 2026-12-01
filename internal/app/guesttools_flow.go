package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/vmstart"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func (a *App) vmSharedDir(name string) string {
	a.mu.Lock()
	dir := filepath.Join(a.cfg.SharedDir(), name)
	a.mu.Unlock()
	return dir
}

func (a *App) guestToolsImagePath(name string) string {
	a.mu.Lock()
	cacheDir := a.cfg.XDGCacheDir()
	a.mu.Unlock()
	return filepath.Join(cacheDir, "reims-go", "guest-tools", name+"-tools.img")
}

// startGuestToolsServer starts the shared localhost HTTP bridge once. Only the
// Guest Tools plugin and the no-plugin-manager fallback may call it; created
// reports whether this call made a new server.
func (a *App) startGuestToolsServer() (srv *guesttools.Server, port int, created bool, err error) {
	a.mu.Lock()
	srv = a.guestTools
	if srv == nil {
		if a.pluginMgr != nil {
			srv = guesttools.NewTransportServer(nil)
		} else {
			srv = guesttools.NewServer(nil)
		}
		srv.SetHostTextHandler(func(vmName, text string) {
			a.mu.Lock()
			mgr := a.pluginMgr
			a.mu.Unlock()
			if mgr != nil && !mgr.Registry().IsActive(builtin.IDInput) {
				return
			}
			a.injectRemoteText(vmName, "", text)
		})
		a.guestTools = srv
		created = true
	}
	a.mu.Unlock()

	port, err = srv.Start(guesttools.DefaultPort)
	if err != nil {
		return nil, 0, created, err
	}
	return srv, port, created, nil
}

// ensureGuestToolsBridge returns the bridge for features built on Guest Tools.
// With the plugin system up it only hands out the server the Guest Tools
// plugin provides, so switching that plugin off really stops the localhost
// listener instead of the next caller starting it again.
func (a *App) ensureGuestToolsBridge() (*guesttools.Server, int, error) {
	a.mu.Lock()
	mgr := a.pluginMgr
	loc := a.cfg.Locale
	a.mu.Unlock()
	if mgr != nil {
		raw, _ := mgr.Registry().LookupService(builtin.ServiceGuestToolsTransport)
		srv, _ := raw.(*guesttools.Server)
		if srv == nil || srv.Port() <= 0 {
			return nil, 0, errors.New(i18n.T(loc, "err.guest_tools_disabled"))
		}
		return srv, srv.Port(), nil
	}
	srv, port, _, err := a.startGuestToolsServer()
	return srv, port, err
}

// guestToolsEnabled reports whether Guest Tools features are available right
// now: always without a plugin manager, else only while its plugin is active.
func (a *App) guestToolsEnabled() bool {
	_, _, err := a.ensureGuestToolsBridge()
	return err == nil
}

// inputBridgeEnv returns REIMS_GO_INPUT_URL and REIMS_GO_INPUT_TOKEN env vars
// for the VM's QEMU/reims-vgpu-window child process so direct WM_CHAR / IME
// commits can forward to reims-go's local text router.
func (a *App) inputBridgeEnv(name, vmDir string) []string {
	if vmDir == "" {
		return nil
	}
	srv, port, err := a.ensureGuestToolsBridge()
	if err != nil || port <= 0 {
		return nil
	}
	cfg, err := guesttools.LoadOrCreateVMConfig(vmDir, name, a.vmSharedDir(name), port)
	if err != nil || cfg.Token == "" {
		return nil
	}
	srv.RegisterVM(validatedDriveConfig(cfg))
	return []string{
		fmt.Sprintf("REIMS_GO_INPUT_URL=http://127.0.0.1:%d/v1/host-text", port),
		"REIMS_GO_INPUT_TOKEN=" + cfg.Token,
	}
}

func (a *App) registerExistingGuestTools(ctx context.Context) {
	srv, port, err := a.ensureGuestToolsBridge()
	if err != nil {
		return
	}
	a.registerVMsWithBridge(ctx, srv, port)
}

// registerVMsWithBridge registers every configured VM's token with srv, so a
// guest agent that is already running reconnects after reims-go restarts or
// the Guest Tools plugin is switched back on.
func (a *App) registerVMsWithBridge(ctx context.Context, srv *guesttools.Server, port int) {
	c, err := a.client()
	if err != nil {
		return
	}
	vms, err := c.List(ctx)
	if err != nil {
		return
	}
	for _, vm := range vms {
		det, err := c.Show(ctx, vm.Name)
		if err != nil || det.Directory == "" {
			continue
		}
		if cfg, ok := guesttools.ReadVMConfig(det.Directory); ok {
			if det.NetworkMode == "bridge" && cfg.ManagementOutPort > 0 && cfg.ManagementInPort > 0 {
				if _, err := srv.EnsureManagementNetwork(cfg); err != nil {
					a.emitLog(vm.Name, networkmsg.Text(a.locale(), "log.management_restore_failed")+" "+networkmsg.Localize(err, a.locale()).Error())
				}
			} else {
				srv.StopManagementNetwork(vm.Name)
			}
			if cfg.SharedDir == "" {
				cfg.SharedDir = a.vmSharedDir(vm.Name)
			}
			if cfg.Port != port {
				cfg.Port = port
				_ = guesttools.SaveVMConfig(det.Directory, cfg)
			}
			srv.RegisterVM(validatedDriveConfig(cfg))
		}
	}
}

func (a *App) populateGuestToolsDetail(d *reims.VMDetail) {
	if d == nil || d.Name == "" {
		return
	}
	d.GuestToolsAttached = reims.HasGuestToolsArgs(d.ExtraArgs)
	d.GuestToolsDisabled = !a.guestToolsEnabled()
	d.SharedDir = a.vmSharedDir(d.Name)
	if cfg, ok := guesttools.ReadVMConfig(d.Directory); ok {
		d.GuestToolsConfigured = true
		d.GuestToolsPreventSleep = cfg.PreventSleep
		if cfg.SharedDir != "" {
			d.SharedDir = cfg.SharedDir
		}
		if srv, _, err := a.ensureGuestToolsBridge(); err == nil {
			srv.RegisterVM(validatedDriveConfig(cfg))
			st := srv.Status(d.Name, 15*time.Second)
			d.GuestToolsConnected = st.Connected
			d.GuestToolsMountMode = st.MountMode
			d.GuestToolsSleepActive = st.SleepActive
			d.GuestToolsAgentVersion = st.AgentVersion
		}
	}
}

// syncGuestTools ensures the host HTTP bridge is running and refreshes the
// REIMSTOOLS HFS+ image before VM start when Guest Tools is configured or attached.
func (a *App) syncGuestTools(c *reims.Client, name string, cur *reims.VMDetail) {
	if cur.Directory == "" {
		return
	}
	attached := reims.HasGuestToolsArgs(cur.ExtraArgs)
	cfg, configured := guesttools.ReadVMConfig(cur.Directory)
	if !attached && !configured {
		return
	}
	srv, port, err := a.ensureGuestToolsBridge()
	if err != nil {
		a.emitLog(name, "Warning: could not start Guest Tools bridge: "+err.Error())
		return
	}
	sharedDir := a.vmSharedDir(name)
	cfg, err = guesttools.LoadOrCreateVMConfig(cur.Directory, name, sharedDir, port)
	if err != nil {
		a.emitLog(name, "Warning: could not load Guest Tools config: "+err.Error())
		return
	}
	merged := reims.StripGuestToolsNetworkArgs(cur.ExtraArgs)
	if cur.NetworkMode == "bridge" {
		cfg, err = srv.EnsureManagementNetwork(cfg)
		if err == nil {
			err = guesttools.SaveVMConfig(cur.Directory, cfg)
		}
		if err != nil {
			a.emitLog(name, networkmsg.Text(a.locale(), "log.management_prepare_failed")+" "+networkmsg.Localize(err, a.locale()).Error())
			return
		}
		tokens, argsErr := reims.GuestToolsNetworkArgs(cur.Directory, cfg.ManagementOutPort, cfg.ManagementInPort)
		if argsErr != nil {
			a.emitLog(name, networkmsg.Localize(argsErr, a.locale()).Error())
			return
		}
		merged = strings.TrimSpace(merged + " " + reims.JoinShellArgs(tokens))
	} else {
		srv.StopManagementNetwork(name)
	}
	srv.RegisterVM(validatedDriveConfig(cfg))
	if attached {
		imgPath := a.guestToolsImagePath(name)
		if err := guesttools.BuildToolsDiskImage(imgPath, cfg); err != nil {
			a.emitLog(name, "Warning: could not refresh REIMSTOOLS disk: "+err.Error())
			return
		}
		merged = reims.MergeGuestToolsArgs(merged, imgPath)
	}
	if merged != cur.ExtraArgs {
		if err := c.Set(context.Background(), reims.SetOpts{Name: name, ExtraArgs: &merged}, io.Discard, io.Discard); err == nil {
			cur.ExtraArgs = merged
		}
	}
}

// AttachGuestTools prepares the per-VM Bearer token, ensures the shared folder
// and localhost bridge are active, builds the read-only REIMSTOOLS HFS+ disk,
// and attaches it to the VM via `reims-ctl set --extra-args`.
func (a *App) AttachGuestTools(name string) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	d, release, err := vmstart.LockMutableVM(a.baseCtx(), c, name)
	if err != nil {
		return err
	}
	defer release()
	srv, port, err := a.ensureGuestToolsBridge()
	if err != nil {
		return err
	}
	sharedDir := a.vmSharedDir(name)
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		return err
	}
	cfg, err := guesttools.LoadOrCreateVMConfig(d.Directory, name, sharedDir, port)
	if err != nil {
		return err
	}
	srv.RegisterVM(validatedDriveConfig(cfg))

	imgPath := a.guestToolsImagePath(name)
	if err := guesttools.BuildToolsDiskImage(imgPath, cfg); err != nil {
		return fmt.Errorf("build REIMSTOOLS disk: %w", err)
	}
	merged := reims.MergeGuestToolsArgs(d.ExtraArgs, imgPath)
	w := vmstart.LineWriter(func(line string) { a.emitLog(name, line) })
	ctx := context.Background()
	if merged != d.ExtraArgs {
		if err := c.Set(ctx, reims.SetOpts{Name: name, ExtraArgs: &merged}, w, w); err != nil {
			return err
		}
	}
	if a.isVMRunning(ctx, c, name, d) {
		a.mu.Lock()
		a.pendingChanges[name] = append(a.pendingChanges[name], PendingChange{
			Field: "guest_tools",
			From:  "detached",
			To:    "attached",
		})
		a.mu.Unlock()
	}
	a.emitLog(name, fmt.Sprintf("Guest Tools disk (REIMSTOOLS) attached on 127.0.0.1:%d; shared folder: %s", port, sharedDir))
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
	return nil
}

// DetachGuestTools removes the REIMSTOOLS installer USB disk from QEMU
// extra-args while keeping the background clipboard/shared-folder bridge active.
func (a *App) DetachGuestTools(name string) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	d, release, err := vmstart.LockMutableVM(a.baseCtx(), c, name)
	if err != nil {
		return err
	}
	defer release()
	stripped := reims.StripGuestToolsArgs(d.ExtraArgs)
	ctx := context.Background()
	w := vmstart.LineWriter(func(line string) { a.emitLog(name, line) })
	if stripped != d.ExtraArgs {
		if err := c.Set(ctx, reims.SetOpts{Name: name, ExtraArgs: &stripped}, w, w); err != nil {
			return err
		}
		if a.isVMRunning(ctx, c, name, d) {
			a.mu.Lock()
			a.pendingChanges[name] = append(a.pendingChanges[name], PendingChange{
				Field: "guest_tools",
				From:  "attached",
				To:    "ejected",
			})
			a.mu.Unlock()
		}
	}
	a.emitLog(name, "Guest Tools disk (REIMSTOOLS) ejected; clipboard & shared folder bridge remains active")
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
	return nil
}

// OpenSharedFolder opens `<DataRoot>/shared/<vmName>` in Windows File Explorer.
func (a *App) OpenSharedFolder(name string) error {
	dir := a.vmSharedDir(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return host.OpenFolder(dir)
}

// SetGuestPreventSleep toggles the live macOS prevent-sleep guard (`caffeinate -dims`)
// for a VM and persists the preference in `.reims-go-tools.json`.
func (a *App) SetGuestPreventSleep(name string, enabled bool) error {
	d, err := a.GetVMDetail(name)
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
	sharedDir := a.vmSharedDir(name)
	cfg, err := guesttools.LoadOrCreateVMConfig(d.Directory, name, sharedDir, port)
	if err != nil {
		return err
	}
	cfg.PreventSleep = enabled
	if err := guesttools.SaveVMConfig(d.Directory, cfg); err != nil {
		return err
	}
	srv.RegisterVM(validatedDriveConfig(cfg))
	srv.SetPreventSleep(name, enabled)
	a.emitLog(name, fmt.Sprintf("Guest Tools prevent-sleep guard set to %v", enabled))
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, "reims:state-changed", true)
	}
	return nil
}

// DeliverFileToGuest opens a file picker and copies the selected host file into
// `<DataRoot>/shared/<vmName>` so it immediately appears inside macOS ReimsShare.
func (a *App) DeliverFileToGuest(name string) (string, error) {
	if a.ctx == nil {
		return "", fmt.Errorf("window not ready")
	}
	picked, err := wailsRuntime.OpenFileDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title: "Select file to send to " + name,
	})
	if err != nil || picked == "" {
		return "", err
	}
	return a.deliverHostFile(name, picked)
}

// DeliverPathsToGuest copies one or more dropped host file paths into
// `<DataRoot>/shared/<vmName>`, skipping directories.
func (a *App) DeliverPathsToGuest(name string, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	var delivered []string
	var lastErr error
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			lastErr = err
			continue
		}
		if st.IsDir() {
			continue
		}
		base, err := a.deliverHostFile(name, p)
		if err != nil {
			lastErr = err
			continue
		}
		delivered = append(delivered, base)
	}
	if len(delivered) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return delivered, nil
}

func (a *App) deliverHostFile(name, picked string) (string, error) {
	sharedDir := a.vmSharedDir(name)
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		return "", err
	}
	src, err := os.Open(picked)
	if err != nil {
		return "", err
	}
	defer src.Close()

	base := filepath.Base(picked)
	dstPath := filepath.Join(sharedDir, base)
	tmp, err := os.CreateTemp(sharedDir, ".reims-deliver-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	a.emitLog(name, fmt.Sprintf("Delivered %s to shared folder (%s)", base, sharedDir))
	return base, nil
}
