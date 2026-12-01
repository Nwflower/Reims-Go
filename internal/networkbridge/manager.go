package networkbridge

import (
	"errors"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

var errBridgePortsUnlinked = networkmsg.Error("bridge_ports_unlinked", nil)

type ipFamily struct {
	Family          int      `json:"family"`
	DHCP            int      `json:"dhcp"`
	AutomaticMetric int      `json:"automatic_metric"`
	Metric          int      `json:"metric"`
	RouterDiscovery int      `json:"router_discovery"`
	MTU             int      `json:"mtu"`
	DNS             []string `json:"dns"`
}
type ipAddress struct {
	Address      string `json:"address"`
	Prefix       int    `json:"prefix"`
	SkipAsSource bool   `json:"skip_as_source"`
}
type ipRoute struct {
	Prefix  string `json:"prefix"`
	NextHop string `json:"next_hop"`
	Metric  int    `json:"metric"`
}
type adapterSnapshot struct {
	GUID      string          `json:"guid"`
	Families  []ipFamily      `json:"families"`
	Addresses []ipAddress     `json:"addresses"`
	Routes    []ipRoute       `json:"routes"`
	Bindings  map[string]bool `json:"bindings"`
}
type bridgeEntry struct {
	Owner   string   `json:"owner"`
	GUID    string   `json:"guid"`
	Name    string   `json:"name"`
	Created bool     `json:"created"`
	Media   []string `json:"media,omitempty"`
}
type bridgeState struct {
	Version        int               `json:"version"`
	BridgeGUID     string            `json:"bridge_guid"`
	Owned          bool              `json:"owned"`
	Adopted        bool              `json:"adopted"`
	Uplinks        []adapterSnapshot `json:"uplinks"`
	Entries        []bridgeEntry     `json:"entries"`
	Phase          string            `json:"phase"`
	OperationOwner string            `json:"operation_owner"`
}

type bridgeDatabase struct {
	Version int            `json:"version"`
	Bridges []*bridgeState `json:"bridges"`
}

// scopedNetwork 限定成员关系，独立网桥之间不共享恢复或删除操作。
type scopedNetwork struct {
	hostNetwork
	guid string
}

func (s *scopedNetwork) adapters() ([]Adapter, error) {
	all, err := s.hostNetwork.adapters()
	if err != nil {
		return nil, err
	}
	var result []Adapter
	for _, a := range all {
		if a.Bridge {
			if s.guid != "" && sameGUID(a.GUID, s.guid) {
				result = append(result, a)
			}
			continue
		}
		if !a.Bridged || (s.guid != "" && sameGUID(a.BridgeGUID, s.guid)) {
			result = append(result, a)
		}
	}
	return result, nil
}
func (s *scopedNetwork) bridgeCommand(args ...string) error {
	if len(args) == 0 {
		return networkmsg.Error("bridge_ops_missing", nil)
	}
	var before []Adapter
	if args[0] == "create" {
		var err error
		before, err = s.hostNetwork.adapters()
		if err != nil {
			return err
		}
	}
	if err := s.hostNetwork.bridgeCommand(args...); err != nil {
		return err
	}
	if args[0] == "create" {
		after, err := s.hostNetwork.adapters()
		if err != nil {
			return err
		}
		var added []Adapter
		for _, a := range after {
			if a.Bridge && findAdapter(before, a.GUID).GUID == "" {
				added = append(added, a)
			}
		}
		if len(added) != 1 {
			return networkmsg.Error("bridge_not_unique", nil)
		}
		s.guid = added[0].GUID
	}
	return nil
}

func findGroup(db *bridgeDatabase, guid, owner string) *bridgeState {
	for _, group := range db.Bridges {
		if guid != "" && sameGUID(group.BridgeGUID, guid) {
			return group
		}
		if owner != "" {
			for _, entry := range group.Entries {
				if entry.Owner == owner {
					return group
				}
			}
			if group.Phase != "" && group.OperationOwner == owner {
				return group
			}
		}
	}
	return nil
}

type hostNetwork interface {
	adapters() ([]Adapter, error)
	snapshot(Adapter) (adapterSnapshot, error)
	restore(adapterSnapshot, Adapter) error
	bridgeCommand(...string) error
	createTap(string, string) (Adapter, error)
	removeTap(Adapter) error
	media(Adapter) ([]string, error)
	setMedia(Adapter, []string) error
	repair(Adapter, Request) ([]string, error)
}

type bridgeManager struct {
	host  hostNetwork
	state *bridgeState
	save  func() error
	notes []string
}

func sameGUID(a, b string) bool {
	return strings.EqualFold(strings.Trim(a, "{}"), strings.Trim(b, "{}"))
}
func findAdapter(adapters []Adapter, guid string) Adapter {
	for _, a := range adapters {
		if sameGUID(a.GUID, guid) {
			return a
		}
	}
	return Adapter{}
}
func findTap(adapters []Adapter, name string) Adapter {
	for _, a := range adapters {
		if a.Name == name && a.Tap {
			return a
		}
	}
	return Adapter{}
}
func bridgeAdapters(adapters []Adapter) []Adapter {
	var result []Adapter
	for _, a := range adapters {
		if a.Bridge {
			result = append(result, a)
		}
	}
	return result
}

func (m *bridgeManager) remember(a Adapter) error {
	for _, saved := range m.state.Uplinks {
		if sameGUID(saved.GUID, a.GUID) {
			return nil
		}
	}
	snapshot, err := m.host.snapshot(a)
	if err != nil {
		return err
	}
	m.state.Uplinks = append(m.state.Uplinks, snapshot)
	return m.save()
}

// adopt 仅接管所有虚拟成员均被已知 Reims VM 引用的旧桥。
func (m *bridgeManager) adopt(adapters []Adapter, req Request) error {
	bridges := bridgeAdapters(adapters)
	if len(bridges) > 1 {
		return networkmsg.Error("bridge_multiple", nil)
	}
	if len(bridges) == 0 {
		return nil
	}
	bridge := bridges[0]
	if m.state.BridgeGUID != "" {
		if !sameGUID(m.state.BridgeGUID, bridge.GUID) {
			return networkmsg.Error("bridge_replaced", nil)
		}
		return nil
	}
	var physical, virtual []Adapter
	for _, a := range adapters {
		if a.Bridged && !a.Bridge {
			if a.Physical {
				physical = append(physical, a)
			} else {
				virtual = append(virtual, a)
			}
		}
	}
	owned := len(virtual) > 0
	for _, a := range virtual {
		if !a.Tap || !strings.HasPrefix(a.Name, "Reims-") || !slices.Contains(req.KnownTaps, a.Name) {
			owned = false
		}
	}
	active := ""
	for _, a := range physical {
		if a.Status == "Up" {
			if active != "" && owned {
				return networkmsg.Error("legacy_multiple_uplinks", nil)
			}
			active = a.GUID
		}
	}
	if req.UplinkGUID != "" {
		active = req.UplinkGUID
	}
	if active == "" && owned {
		return networkmsg.Error("legacy_no_uplink", nil)
	}
	bridgeIP, err := m.host.snapshot(bridge)
	if err != nil {
		return err
	}
	var backups []adapterSnapshot
	for _, a := range physical {
		saved, err := m.host.snapshot(a)
		if err != nil {
			return err
		}
		if sameGUID(a.GUID, active) {
			saved = bridgeIP
			saved.GUID = a.GUID
		} else {
			saved.Families = []ipFamily{{Family: 2, DHCP: 1, AutomaticMetric: 1, RouterDiscovery: 1}, {Family: 23, DHCP: 1, AutomaticMetric: 1, RouterDiscovery: 1}}
			saved.Addresses = nil
			saved.Routes = nil
		}
		saved.Bindings = map[string]bool{"ms_tcpip": true, "ms_tcpip6": true}
		backups = append(backups, saved)
	}
	m.state.BridgeGUID = bridge.GUID
	m.state.Owned = owned
	m.state.Adopted = true
	m.state.Uplinks = backups
	m.notes = append(m.notes, "network.note.legacy_bridge")
	return m.save()
}

func (m *bridgeManager) ensure(req Request) error {
	return m.ensureOnce(req, true)
}

func (m *bridgeManager) ensureOnce(req Request, allowRebuild bool) error {
	adapters, err := m.host.adapters()
	if err != nil {
		return err
	}
	busy := make([]string, 0, len(req.BusyTaps))
	for _, name := range req.BusyTaps {
		if findTap(adapters, name).GUID != "" {
			busy = append(busy, name)
		}
	}
	req.BusyTaps = busy
	uplink := findAdapter(adapters, req.UplinkGUID)
	if !uplink.Physical || uplink.Status != "Up" {
		return networkmsg.Error("wired_uplink_down", nil)
	}
	if slices.Contains(req.BusyTaps, req.TapName) {
		return networkmsg.Error("tap_running", nil)
	}
	if err := m.adopt(adapters, req); err != nil {
		return err
	}
	var different []Adapter
	for _, a := range adapters {
		if a.Physical && a.Bridged && !sameGUID(a.GUID, uplink.GUID) {
			different = append(different, a)
		}
	}
	if len(different) > 0 {
		others := len(req.BusyTaps) > 0 || !m.state.Owned
		for _, entry := range m.state.Entries {
			if entry.Owner != req.Owner {
				others = true
			}
		}
		// 尚未接管的旧 TAP 也可能属于另一台停机的虚拟机。
		for _, a := range adapters {
			if a.Tap && a.Bridged && a.Name != req.TapName {
				others = true
			}
		}
		if others {
			return networkmsg.Error("bridge_shared_busy", nil)
		}
	}
	if err := m.remember(uplink); err != nil {
		return err
	}
	m.state.Phase = "ensure"
	if err := m.save(); err != nil {
		return err
	}
	tap := findTap(adapters, req.TapName)
	for _, entry := range m.state.Entries {
		if entry.Name == req.TapName && entry.Owner != req.Owner {
			return networkmsg.Error("tap_other_owner", nil)
		}
	}
	created := false
	if tap.GUID == "" {
		for _, a := range adapters {
			if a.Name == req.TapName {
				return networkmsg.Error("tap_name_conflict", nil)
			}
		}
		tap, err = m.host.createTap(req.TapName, req.DriverDir)
		if err != nil {
			if tap.GUID != "" {
				m.state.Entries = append(m.state.Entries, bridgeEntry{Owner: req.Owner, GUID: tap.GUID, Name: tap.Name, Created: true})
				_ = m.save()
			}
			return err
		}
		created = true
	}
	var existing *bridgeEntry
	for i := range m.state.Entries {
		if m.state.Entries[i].Owner == req.Owner {
			existing = &m.state.Entries[i]
			break
		}
	}
	if existing != nil && !sameGUID(existing.GUID, tap.GUID) {
		return networkmsg.Error("tap_replaced", nil)
	}
	if existing == nil {
		media, err := m.host.media(tap)
		if err != nil {
			return err
		}
		m.state.Entries = append(m.state.Entries, bridgeEntry{Owner: req.Owner, GUID: tap.GUID, Name: tap.Name, Created: created, Media: media})
		if err := m.save(); err != nil {
			return err
		}
	}
	if err := m.host.setMedia(tap, []string{"1"}); err != nil {
		return err
	}
	bridge := findAdapter(adapters, m.state.BridgeGUID)
	if bridge.GUID == "" {
		m.state.Owned = true
		if err := m.save(); err != nil {
			return err
		}
		// TAP 优先初始化，避免物理出口先入桥后 TAP 配置成功但内部端口未接通。
		if err := m.host.bridgeCommand("create", tap.GUID, uplink.GUID); err != nil {
			return err
		}
		updated, err := m.host.adapters()
		if err != nil {
			return err
		}
		bridges := bridgeAdapters(updated)
		if len(bridges) != 1 {
			return networkmsg.Error("bridge_created_not_unique", nil)
		}
		bridge = bridges[0]
		m.state.BridgeGUID = bridge.GUID
		if err := m.save(); err != nil {
			return err
		}
		for _, saved := range m.state.Uplinks {
			if sameGUID(saved.GUID, uplink.GUID) {
				if err := m.host.restore(saved, bridge); err != nil {
					return err
				}
				break
			}
		}
	} else {
		if !uplink.Bridged {
			if err := m.host.bridgeCommand("add", uplink.GUID, "to", bridge.GUID); err != nil {
				return err
			}
		}
		if !tap.Bridged {
			if err := m.host.bridgeCommand("add", tap.GUID, "to", bridge.GUID); err != nil {
				return err
			}
		}
		if len(different) > 0 {
			for _, saved := range m.state.Uplinks {
				if sameGUID(saved.GUID, uplink.GUID) {
					if err := m.host.restore(saved, bridge); err != nil {
						return err
					}
				}
			}
			for _, a := range different {
				if err := m.host.bridgeCommand("remove", a.GUID, "from", bridge.GUID); err != nil {
					return err
				}
				for _, saved := range m.state.Uplinks {
					if sameGUID(saved.GUID, a.GUID) {
						if err := m.host.restore(saved, a); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	notes, err := m.host.repair(bridge, req)
	m.notes = append(m.notes, notes...)
	if err != nil {
		if allowRebuild && errors.Is(err, errBridgePortsUnlinked) {
			adapters, readErr := m.host.adapters()
			if readErr != nil {
				return errors.Join(err, readErr)
			}
			if m.canRebuild(req, adapters) {
				// 保留 TAP 身份及卸载责任，按原快照先恢复出口，再以 TAP 优先重建一次。
				entries := slices.Clone(m.state.Entries)
				releaseReq := req
				releaseReq.KeepTap = true
				if releaseErr := m.release(releaseReq); releaseErr != nil {
					return errors.Join(err, releaseErr)
				}
				m.state.Entries = entries
				m.state.Phase = "ensure"
				if saveErr := m.save(); saveErr != nil {
					return saveErr
				}
				if rebuildErr := m.ensureOnce(req, false); rebuildErr != nil {
					return rebuildErr
				}
				m.notes = append(m.notes, "network.note.bridge_rebuilt")
				return nil
			}
		}
		return err
	}
	m.state.Phase = ""
	return m.save()
}

func (m *bridgeManager) canRebuild(req Request, adapters []Adapter) bool {
	if !m.state.Owned || len(req.BusyTaps) != 0 || m.state.BridgeGUID == "" {
		return false
	}
	for _, entry := range m.state.Entries {
		if entry.Owner != req.Owner {
			return false
		}
	}
	tap := findTap(adapters, req.TapName)
	for _, member := range adapters {
		if member.Bridge || !member.Bridged || !sameGUID(member.BridgeGUID, m.state.BridgeGUID) {
			continue
		}
		if !sameGUID(member.GUID, tap.GUID) && !sameGUID(member.GUID, req.UplinkGUID) {
			return false
		}
	}
	return tap.GUID != ""
}

func (m *bridgeManager) release(req Request) error {
	if req.RemoveTap && (req.KeepTap || !strings.HasPrefix(req.TapName, "Reims-") || !slices.Contains(req.KnownTaps, req.TapName)) {
		return networkmsg.Error("tap_cleanup_scope", nil)
	}
	adapters, err := m.host.adapters()
	if err != nil {
		return err
	}
	if slices.Contains(req.BusyTaps, req.TapName) {
		return networkmsg.Error("tap_running", nil)
	}
	if tap := findTap(adapters, req.TapName); tap.Bridged && m.state.BridgeGUID == "" {
		if err := m.adopt(adapters, req); err != nil {
			return err
		}
	}
	if req.RemoveTap {
		for _, entry := range m.state.Entries {
			if entry.Owner == req.Owner {
				tap := findAdapter(adapters, entry.GUID)
				if tap.GUID != "" && (!tap.Tap || !strings.HasPrefix(tap.Name, "Reims-") || !slices.Contains(req.KnownTaps, tap.Name)) {
					return networkmsg.Error("tap_identity_mismatch", nil)
				}
			}
		}
	}
	m.state.Phase = "release"
	if err := m.save(); err != nil {
		return err
	}
	entries := slices.Clone(m.state.Entries)
	if !slices.ContainsFunc(entries, func(e bridgeEntry) bool { return e.Owner == req.Owner }) {
		if tap := findTap(adapters, req.TapName); tap.GUID != "" {
			entries = append(entries, bridgeEntry{Owner: req.Owner, GUID: tap.GUID, Name: tap.Name})
		}
	}
	for _, entry := range entries {
		if entry.Owner != req.Owner {
			continue
		}
		tap := findAdapter(adapters, entry.GUID)
		if tap.Bridged && m.state.BridgeGUID != "" {
			if err := m.host.bridgeCommand("remove", tap.GUID, "from", m.state.BridgeGUID); err != nil {
				return err
			}
		}
		if tap.GUID != "" {
			if len(entry.Media) > 0 {
				if err := m.host.setMedia(tap, entry.Media); err != nil {
					return err
				}
			}
			if req.RemoveTap && (!strings.HasPrefix(tap.Name, "Reims-") || !slices.Contains(req.KnownTaps, tap.Name)) {
				return networkmsg.Error("tap_identity_mismatch", nil)
			}
			if (entry.Created && !req.KeepTap) || req.RemoveTap {
				if err := m.host.removeTap(tap); err != nil {
					return err
				}
			}
		}
		m.state.Entries = slices.DeleteFunc(m.state.Entries, func(e bridgeEntry) bool { return e.Owner == req.Owner })
		if err := m.save(); err != nil {
			return err
		}
	}
	adapters, err = m.host.adapters()
	if err != nil {
		return err
	}
	virtualMember := slices.ContainsFunc(adapters, func(a Adapter) bool { return a.Bridged && !a.Physical && !a.Bridge })
	if len(m.state.Entries) == 0 && m.state.Owned && !virtualMember {
		if findAdapter(adapters, m.state.BridgeGUID).GUID != "" {
			if err := m.host.bridgeCommand("destroy", m.state.BridgeGUID); err != nil {
				return err
			}
		}
		for _, saved := range m.state.Uplinks {
			if err := m.host.restore(saved, findAdapter(adapters, saved.GUID)); err != nil {
				return networkmsg.Error("physical_restore", err)
			}
		}
		m.state.BridgeGUID = ""
		m.state.Owned = false
		m.state.Uplinks = nil
	} else if virtualMember {
		m.notes = append(m.notes, "network.note.bridge_retained")
	}
	m.state.Phase = ""
	return m.save()
}
