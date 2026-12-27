package macosdriver

import (
	"fmt"

	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/vmuplink"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// keyProviderNetwork owns the main network card of a VM whose only uplink is
// a plugin network provider. The desktop attaches the provider before start.
const keyProviderNetwork = "provider-network"

// prepareProviderNetwork adds the frame channel card for provider mode and
// clears it in every other mode. The card uses the bridge's netdev ID, so
// suspend, resume and link refresh treat both channels the same way.
func prepareProviderNetwork(tmpDir string, cur reims.VMDetail, in *plugin.StartIntent) error {
	rec, err := reims.ReadNetworkRecord(cur.Directory)
	if err != nil {
		return err
	}
	if reims.EffectiveNetworkMode(cur.Network, cur.ExtraArgs, rec) != "provider" {
		in.ClearKeys = append(in.ClearKeys, keyProviderNetwork)
		return nil
	}
	// The host attached the provider on this same file and address.
	sock, mac, err := vmuplink.Channel(cur, tmpDir, false)
	if err != nil {
		return err
	}
	tokens, err := reims.PacketBridgeUnixTokens(mac, sock)
	if err != nil {
		return fmt.Errorf("prepare plugin network card: %w", err)
	}
	in.Args = append(in.Args, plugin.ArgFragment{PluginID: in.PluginID, Key: keyProviderNetwork,
		Tokens: tokens, Builtin: true, Priority: 78})
	return nil
}

// keepCloneProvider gives a clone the source's plugin uplink. Falling back to
// the built-in network would give a VM meant to reach the network only through
// the provider a direct path. The clone gets its own channel file at start.
func keepCloneProvider(src reims.VMDetail, cloneDir string) error {
	if src.NetworkMode != "provider" {
		return nil
	}
	rec, err := reims.ReadNetworkRecord(src.Directory)
	if err != nil {
		return err
	}
	return reims.SaveNetworkRecord(cloneDir, reims.NetworkRecord{Version: 1, Mode: "provider", Provider: rec.Provider})
}
