package pluginproto

// Network providers. A plugin that declares contributes.networkProviders
// serves the two plugin-side methods below. The host owns the VM's network
// device, the socket path and the switch between providers; the plugin owns
// only the far end of one frame channel per VM. Every frame the guest sends
// goes to that channel and nowhere else, so a provider that is absent, stops
// or fails leaves the guest offline instead of falling back to another path.

// Plugin-side methods the host calls on a network provider.
const (
	NetworkAttachMethod = "network/attach"
	NetworkDetachMethod = "network/detach"
)

// NetworkTransportQEMUStream is the only transport the host offers. The
// plugin listens on SocketPath as an AF_UNIX stream server. QEMU is the only
// client that sends frames; it reconnects about once a second after a
// disconnect. Each Ethernet frame is sent as a 32-bit big-endian length
// followed by that many bytes, in both directions.
//
// The Sidecar process itself must create the listening socket. The host checks
// this with the operating system (the listener's process ID) after attach and
// before it removes an abandoned socket, by connecting and closing without
// sending data. A plugin must keep serving its QEMU connection when such a
// connection arrives, and must not spawn the listener in a child process.
const NetworkTransportQEMUStream = "qemu-stream"

// MaxNetworkFrameBytes is the largest frame either side may send. A longer
// length prefix means the peer is broken, and the receiver closes the
// connection.
const MaxNetworkFrameBytes = 65536

// MinNetworkFrameBytes is the smallest frame either side may send: one
// Ethernet header.
const MinNetworkFrameBytes = 14

// NetworkAttachParams is the payload of network/attach. The plugin must be
// listening on SocketPath when it answers. Attach is idempotent: the host
// sends it again for a VM that is already attached after the plugin restarted
// or the desktop host started while the VM was running. The host derives
// SocketPath itself and removes only an abandoned socket there before attach.
type NetworkAttachParams struct {
	ProviderID string `json:"provider_id"`
	Ref        VMRef  `json:"ref"`
	Transport  string `json:"transport"`
	SocketPath string `json:"socket_path"`
	// GuestMAC is the address of the guest's network card, in lower-case
	// colon form.
	GuestMAC string `json:"guest_mac"`
}

// NetworkAttachResult is the result of network/attach.
type NetworkAttachResult struct {
	Listening bool `json:"listening"`
}

// NetworkDetachParams is the payload of network/detach. The plugin closes the
// listener and every connection for Ref and removes the socket file. Detaching
// a VM that is not attached succeeds. The host then checks that nothing listens
// on the channel; a listener that remains counts as a failed release.
type NetworkDetachParams struct {
	ProviderID string `json:"provider_id"`
	Ref        VMRef  `json:"ref"`
}
