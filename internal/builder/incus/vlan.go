package incus

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/globalcptc/laforge/internal/builder"
	"github.com/globalcptc/laforge/internal/render"
)

// VLAN network mode.
//
// In vlan mode the Incus host already has a Linux bridge for every site VLAN
// (one bridge per VLAN such as br-vlan110, or one VLAN-aware trunk bridge), and
// the managed switches carry the VLANs between hosts. LaForge never creates,
// reconfigures or deletes those bridges: DeployNetwork only checks the bridge
// exists, DestroyNetwork does nothing, and each guest NIC is a `bridged` NIC on
// the mapped parent (optionally tagged with `vlan=`). With no Incus DHCP on such
// a bridge, guests are addressed statically: cloud-init / cloudbase-init
// network-config for hosts, the LaForge agent for native OCI containers.

// NetworkModeVLAN is Config.NetworkType for pre-existing VLAN bridges.
const NetworkModeVLAN = "vlan"

// vlanRefPrefix marks a network external_ref that names a pre-existing bridge.
// DestroyNetwork never deletes one, whatever the builder's current mode.
const vlanRefPrefix = "vlan:"

// teamPlaceholder is replaced with the team number in a VLANNetwork.Parent.
const teamPlaceholder = "{team}"

// VLANNetworks is a builder config's incus_vlan_networks column: the site
// networks environments on this builder may use, each on an existing bridge
// (and VLAN) with the site's subnet. One list, shared by every vlan host in the
// pool -- VLANs and subnets are a site-wide fact. An environment can only use a
// network listed here, and its network's CIDR must match the one here.
type VLANNetworks struct {
	// DNSServers is the default resolver list written into guest network config.
	DNSServers []string `json:"dns_servers,omitempty"`
	// Networks is keyed by network name ("corp", "dmz"), the name environments
	// use for it in content.
	Networks map[string]VLANNetwork `json:"networks,omitempty"`
}

// VLANNetwork is one site network: its subnet, and the bridge (and VLAN) each
// team's copy of it is on.
type VLANNetwork struct {
	// CIDR is the site subnet on this VLAN (the router's interface is in it).
	// Required. Guests are addressed from it, and the content network of the
	// same name must declare the same CIDR, so content and site agree.
	CIDR string `json:"cidr"`
	// Parent is the host bridge. "{team}" is replaced with the team number, for
	// one bridge per team (br-t{team}-corp).
	Parent string `json:"parent"`
	// VLAN is team 1's VLAN ID, set as `vlan=` on the guest's bridged NIC (the
	// parent must be a VLAN-aware bridge). 0 = untagged: the bridge itself is on
	// the VLAN.
	VLAN int `json:"vlan,omitempty"`
	// VLANStep is added per team: team t gets VLAN + (t-1)*VLANStep.
	VLANStep int `json:"vlan_step,omitempty"`
	// Gateway is the guests' default gateway, inside CIDR. Empty = CIDR's .1.
	Gateway string `json:"gateway,omitempty"`
	// DNSServers overrides VLANNetworks.DNSServers for this network.
	DNSServers []string `json:"dns_servers,omitempty"`
	// MTU, when set, is written into the guest network config.
	MTU int `json:"mtu,omitempty"`
}

// vlanSegment is one content network resolved for one team.
type vlanSegment struct {
	Network string
	Parent  string
	VLAN    int // 0 = untagged
	Gateway string
	DNS     []string
	MTU     int
	Prefix  int // the network CIDR's prefix length
}

// ref is the network external_ref DeployNetwork returns for a segment.
func (s vlanSegment) ref() string {
	if s.VLAN > 0 {
		return vlanRefPrefix + s.Parent + "." + strconv.Itoa(s.VLAN)
	}
	return vlanRefPrefix + s.Parent
}

// isVLANRef reports whether an external_ref names a pre-existing bridge.
func isVLANRef(ref string) bool { return strings.HasPrefix(ref, vlanRefPrefix) }

// parentFor and vlanFor are the per-team resolution of one mapping row.
func (n VLANNetwork) parentFor(team int) string {
	return strings.ReplaceAll(n.Parent, teamPlaceholder, strconv.Itoa(team))
}

func (n VLANNetwork) vlanFor(team int) int {
	if n.VLAN == 0 {
		return 0
	}
	return n.VLAN + (team-1)*n.VLANStep
}

// templated reports whether each team gets its own bridge name.
func (n VLANNetwork) templated() bool { return strings.Contains(n.Parent, teamPlaceholder) }

// Validate checks the mapping's static shape (no hoster calls, no team count).
func (v VLANNetworks) Validate() error {
	if len(v.Networks) == 0 {
		return errors.New("vlan networking needs at least one network mapped to a bridge")
	}
	for _, s := range v.DNSServers {
		if _, err := netip.ParseAddr(strings.TrimSpace(s)); err != nil {
			return fmt.Errorf("dns server %q is not an IP address", s)
		}
	}
	names := make([]string, 0, len(v.Networks))
	for name := range v.Networks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		n := v.Networks[name]
		if strings.TrimSpace(name) == "" {
			return errors.New("a vlan network mapping has an empty network name")
		}
		cidr, err := n.prefix()
		if err != nil {
			return fmt.Errorf("network %q: %w", name, err)
		}
		if strings.TrimSpace(n.Parent) == "" {
			return fmt.Errorf("network %q: parent bridge is required", name)
		}
		if strings.ContainsAny(strings.ReplaceAll(n.Parent, teamPlaceholder, ""), " /{}") {
			return fmt.Errorf("network %q: parent %q is not a valid bridge name (only {team} may be templated)", name, n.Parent)
		}
		if n.VLAN < 0 || n.VLAN > 4094 {
			return fmt.Errorf("network %q: vlan %d is outside 1-4094", name, n.VLAN)
		}
		if n.VLANStep < 0 {
			return fmt.Errorf("network %q: vlan_step must not be negative", name)
		}
		if n.VLANStep > 0 && n.VLAN == 0 {
			return fmt.Errorf("network %q: vlan_step needs a vlan", name)
		}
		if n.Gateway != "" {
			a, err := netip.ParseAddr(n.Gateway)
			if err != nil || !a.Is4() {
				return fmt.Errorf("network %q: gateway %q is not an IPv4 address", name, n.Gateway)
			}
			if !cidr.Contains(a) {
				return fmt.Errorf("network %q: gateway %s is not inside %s", name, n.Gateway, n.CIDR)
			}
		}
		for _, s := range n.DNSServers {
			if _, err := netip.ParseAddr(strings.TrimSpace(s)); err != nil {
				return fmt.Errorf("network %q: dns server %q is not an IP address", name, s)
			}
		}
		if n.MTU != 0 && (n.MTU < 576 || n.MTU > 9216) {
			return fmt.Errorf("network %q: mtu %d is outside 576-9216", name, n.MTU)
		}
	}
	return nil
}

// ValidateTeams checks teams 1..teams on a single host: see ValidateTeamsOnHosts.
func (v VLANNetworks) ValidateTeams(teams int) error { return v.ValidateTeamsOnHosts(teams, 1) }

// ValidateTeamsOnHosts checks that teams 1..teams resolve to valid segments:
// every VLAN in range, and no two (network, team) pairs on the same bridge and
// VLAN ON THE SAME HOST -- which would put two teams, or two networks, on one
// broadcast domain. Team t is on host (t-1) % hosts, as the pool places it.
// Teams on different hosts may reuse a bridge name and VLAN: each host is its
// own LAN, so team 1's ct-corp on host 1 and team 7's ct-corp on host 7 are
// separate segments.
func (v VLANNetworks) ValidateTeamsOnHosts(teams, hosts int) error {
	if hosts < 1 {
		hosts = 1
	}
	type owner struct {
		network string
		team    int
	}
	seen := map[string]owner{}
	names := make([]string, 0, len(v.Networks))
	for name := range v.Networks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		n := v.Networks[name]
		for t := 1; t <= teams; t++ {
			vlan := n.vlanFor(t)
			if n.VLAN > 0 && (vlan < 1 || vlan > 4094) {
				return fmt.Errorf("network %q: team %d resolves to vlan %d, outside 1-4094; lower vlan_step or vlan", name, t, vlan)
			}
			host := (t - 1) % hosts
			key := strconv.Itoa(host) + "\x00" + n.parentFor(t) + "\x00" + strconv.Itoa(vlan)
			if prev, ok := seen[key]; ok {
				what := fmt.Sprintf("bridge %s", n.parentFor(t))
				if vlan > 0 {
					what += fmt.Sprintf(" vlan %d", vlan)
				}
				where := "the same host"
				if hosts > 1 {
					where = fmt.Sprintf("host %d", host+1)
				}
				return fmt.Errorf("network %q team %d and network %q team %d both resolve to %s on %s; give each team on a host its own VLAN (vlan_step) or bridge ({team} in parent)", prev.network, prev.team, name, t, what, where)
			}
			seen[key] = owner{name, t}
		}
	}
	return nil
}

// prefix parses the network's CIDR: an IPv4 network address (no host bits)
// with room for a gateway and guests.
func (n VLANNetwork) prefix() (netip.Prefix, error) {
	if strings.TrimSpace(n.CIDR) == "" {
		return netip.Prefix{}, errors.New("cidr is required (the site subnet on this VLAN)")
	}
	p, err := netip.ParsePrefix(strings.TrimSpace(n.CIDR))
	if err != nil || !p.Addr().Is4() {
		return netip.Prefix{}, fmt.Errorf("cidr %q is not an IPv4 CIDR", n.CIDR)
	}
	if p.Masked() != p {
		return netip.Prefix{}, fmt.Errorf("cidr %q has host bits set; use %s", n.CIDR, p.Masked())
	}
	if p.Bits() > 30 {
		return netip.Prefix{}, fmt.Errorf("cidr %q is too small for a gateway and guests", n.CIDR)
	}
	return p, nil
}

// sameCIDR reports whether two CIDR strings name the same network.
func sameCIDR(a, b string) bool {
	pa, errA := netip.ParsePrefix(strings.TrimSpace(a))
	pb, errB := netip.ParsePrefix(strings.TrimSpace(b))
	return errA == nil && errB == nil && pa.Masked() == pb.Masked()
}

// ValidateNetworks checks an environment's networks (name -> content CIDR)
// against the builder's: every one must be listed here, with the same CIDR.
func (v VLANNetworks) ValidateNetworks(networks map[string]string) error {
	names := make([]string, 0, len(networks))
	for n := range networks {
		names = append(names, n)
	}
	sort.Strings(names)
	var missing, mismatched []string
	for _, name := range names {
		n, ok := v.Networks[name]
		if !ok {
			missing = append(missing, name)
			continue
		}
		if cidr := networks[name]; cidr != "" && !sameCIDR(cidr, n.CIDR) {
			mismatched = append(mismatched, fmt.Sprintf("%s (content %s, builder %s)", name, cidr, n.CIDR))
		}
	}
	var problems []string
	if len(missing) > 0 {
		problems = append(problems, fmt.Sprintf("network(s) %s are not available on this builder; add them to its VLAN Networks", strings.Join(missing, ", ")))
	}
	if len(mismatched) > 0 {
		problems = append(problems, fmt.Sprintf("network CIDR(s) don't match the site: %s; change the content or the builder so they agree", strings.Join(mismatched, "; ")))
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, ". "))
	}
	return nil
}

// resolve maps one network for one team onto its segment, addressed from the
// builder's CIDR. contentCIDR is the content network's CIDR: when set it must
// match the builder's, or guests would be addressed outside the site subnet.
func (v VLANNetworks) resolve(network, team, contentCIDR string) (vlanSegment, error) {
	n, ok := v.Networks[network]
	if !ok {
		return vlanSegment{}, fmt.Errorf("%w: network %q is not available on this builder; add it to the builder's VLAN Networks", builder.ErrPermanentConfig, network)
	}
	if contentCIDR != "" && !sameCIDR(contentCIDR, n.CIDR) {
		return vlanSegment{}, fmt.Errorf("%w: network %q: content CIDR %s doesn't match the builder's %s", builder.ErrPermanentConfig, network, contentCIDR, n.CIDR)
	}
	cidr := strings.TrimSpace(n.CIDR)
	t, err := strconv.Atoi(team)
	if err != nil || t < 1 {
		return vlanSegment{}, fmt.Errorf("vlan networking needs a positive team number, got %q", team)
	}
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return vlanSegment{}, fmt.Errorf("%w: network %q: cidr %q: %v", builder.ErrPermanentConfig, network, cidr, err)
	}
	gateway := n.Gateway
	if gateway == "" {
		gateway, err = render.Address(cidr, 1)
		if err != nil {
			return vlanSegment{}, fmt.Errorf("network %q: default gateway: %w", network, err)
		}
	} else if a, err := netip.ParseAddr(gateway); err != nil || !prefix.Contains(a) {
		return vlanSegment{}, fmt.Errorf("%w: network %q: gateway %s is not inside %s", builder.ErrPermanentConfig, network, gateway, cidr)
	}
	dns := n.DNSServers
	if len(dns) == 0 {
		dns = v.DNSServers
	}
	vlan := n.vlanFor(t)
	if n.VLAN > 0 && (vlan < 1 || vlan > 4094) {
		return vlanSegment{}, fmt.Errorf("%w: network %q: team %d resolves to vlan %d, outside 1-4094", builder.ErrPermanentConfig, network, t, vlan)
	}
	return vlanSegment{
		Network: network, Parent: n.parentFor(t), VLAN: vlan,
		Gateway: gateway, DNS: dns, MTU: n.MTU, Prefix: prefix.Bits(),
	}, nil
}

// guestMAC is a guest NIC's deterministic MAC address (the Incus OUI plus three
// bytes of the instance's external name), so the guest network config can match
// the NIC by MAC -- inside a VM it is not called eth0.
func guestMAC(externalName string) string {
	sum := sha256.Sum256([]byte(externalName))
	return fmt.Sprintf("00:16:3e:%02x:%02x:%02x", sum[0], sum[1], sum[2])
}

// vlanNIC is a guest's bridged NIC on its segment.
func vlanNIC(seg vlanSegment, externalName string) map[string]string {
	nic := map[string]string{"type": "nic", "nictype": "bridged", "parent": seg.Parent, "hwaddr": guestMAC(externalName)}
	if seg.VLAN > 0 {
		nic["vlan"] = strconv.Itoa(seg.VLAN)
	}
	return nic
}

// guestNetworkConfig renders cloud-init network-config v1 -- read by both
// cloud-init and cloudbase-init (NoCloud) -- giving the guest its static address.
func guestNetworkConfig(seg vlanSegment, mac, address string) string {
	var b strings.Builder
	b.WriteString("version: 1\nconfig:\n  - type: physical\n    name: eth0\n")
	fmt.Fprintf(&b, "    mac_address: %q\n", mac)
	if seg.MTU > 0 {
		fmt.Fprintf(&b, "    mtu: %d\n", seg.MTU)
	}
	b.WriteString("    subnets:\n      - type: static\n")
	fmt.Fprintf(&b, "        address: %s/%d\n", address, seg.Prefix)
	if seg.Gateway != "" {
		fmt.Fprintf(&b, "        gateway: %s\n", seg.Gateway)
	}
	if len(seg.DNS) > 0 {
		quoted := make([]string, len(seg.DNS))
		for i, d := range seg.DNS {
			quoted[i] = strconv.Quote(strings.TrimSpace(d))
		}
		fmt.Fprintf(&b, "        dns_nameservers: [%s]\n", strings.Join(quoted, ", "))
	}
	return b.String()
}

// agentNetworkEnv is the environment a native OCI container's agent reads to
// set its own static address (see agent/src/netsetup.rs).
func agentNetworkEnv(seg vlanSegment, address string) map[string]string {
	env := map[string]string{
		"LAFORGE_NET_IFACE":   "eth0",
		"LAFORGE_NET_ADDRESS": fmt.Sprintf("%s/%d", address, seg.Prefix),
	}
	if seg.Gateway != "" {
		env["LAFORGE_NET_GATEWAY"] = seg.Gateway
	}
	if len(seg.DNS) > 0 {
		env["LAFORGE_NET_DNS"] = strings.Join(seg.DNS, ",")
	}
	if seg.MTU > 0 {
		env["LAFORGE_NET_MTU"] = strconv.Itoa(seg.MTU)
	}
	return env
}

// deployVLANNetwork is DeployNetwork in vlan mode: resolve the segment, check
// the bridge is there and safe to attach to, and create nothing.
func (b *Builder) deployVLANNetwork(ctx context.Context, spec builder.NetworkSpec) (string, error) {
	seg, err := b.Config.VLANNetworks.resolve(spec.Name, spec.Team, spec.CIDR)
	if err != nil {
		return "", err
	}
	st, err := b.bridgeState(ctx, seg.Parent, false)
	if err != nil {
		return "", err
	}
	if msg := st.attachError(seg); msg != "" {
		if !st.Exists {
			// The operator may still be building it: retryable.
			return "", fmt.Errorf("network %q (team %s): %s on Incus host %s", spec.Name, spec.Team, msg, b.serverName(ctx))
		}
		return "", fmt.Errorf("%w: network %q (team %s): %s on Incus host %s", builder.ErrPermanentConfig, spec.Name, spec.Team, msg, b.serverName(ctx))
	}
	return seg.ref(), nil
}

// bridgeInfo is what the Incus API reports about one host interface.
type bridgeInfo struct {
	Exists, Managed, Up bool
	Type                string
	Address             string // a managed network's own ipv4.address
	MTU                 int
	VLANFiltering       bool
	UplinkPort          string
	UplinkVLAN          int
}

// attachError is why a guest must not be attached to this bridge, "" if it may.
func (s bridgeInfo) attachError(seg vlanSegment) string {
	switch {
	case !s.Exists:
		return fmt.Sprintf("bridge %s does not exist", seg.Parent)
	case strings.HasPrefix(seg.Parent, "lf-"):
		return fmt.Sprintf("bridge %s is a LaForge-managed network, not a site VLAN bridge", seg.Parent)
	case s.Managed && s.Address != "" && s.Address != "none":
		return fmt.Sprintf("bridge %s is an Incus-managed network with its own address %s (it would NAT and serve DHCP on the VLAN)", seg.Parent, s.Address)
	case s.Type != "" && s.Type != "bridge":
		return fmt.Sprintf("%s is a %s interface, not a bridge", seg.Parent, s.Type)
	case seg.VLAN > 0 && s.stateKnown() && !s.VLANFiltering:
		return fmt.Sprintf("bridge %s has VLAN filtering off, so it cannot tag guests onto vlan %d (enable vlan_filtering, or map an untagged per-VLAN bridge)", seg.Parent, seg.VLAN)
	}
	return ""
}

// stateKnown reports whether the bridge's live state was read (an MTU is always
// reported when it was).
func (s bridgeInfo) stateKnown() bool { return s.MTU > 0 }

// bridgeState reads one interface's config and live state. uplink also resolves
// the VID of the bridge's VLAN sub-interface port, when it has one (one extra
// request per port, skipping instance veths/taps).
func (b *Builder) bridgeState(ctx context.Context, name string, uplink bool) (bridgeInfo, error) {
	var info bridgeInfo
	raw, err := b.Client.get(ctx, "/1.0/networks/"+url.PathEscape(name))
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.NotFound() {
			return info, nil
		}
		return info, fmt.Errorf("reading bridge %s: %w", name, err)
	}
	var net struct {
		Type    string            `json:"type"`
		Managed bool              `json:"managed"`
		Config  map[string]string `json:"config"`
	}
	if err := json.Unmarshal(raw, &net); err != nil {
		return info, fmt.Errorf("decoding bridge %s: %w", name, err)
	}
	info.Exists, info.Managed, info.Type, info.Address = true, net.Managed, net.Type, net.Config["ipv4.address"]

	raw, err = b.Client.get(ctx, "/1.0/networks/"+url.PathEscape(name)+"/state")
	if err != nil {
		// Older servers without network state: existence is still known.
		return info, nil
	}
	var st netState
	if err := json.Unmarshal(raw, &st); err != nil {
		return info, fmt.Errorf("decoding bridge %s state: %w", name, err)
	}
	info.Up, info.MTU = strings.EqualFold(st.State, "up"), st.MTU
	if st.Bridge != nil {
		info.VLANFiltering = st.Bridge.VLANFiltering
		if uplink {
			for _, port := range st.Bridge.UpperDevices {
				if isInstancePort(port) {
					continue
				}
				raw, err := b.Client.get(ctx, "/1.0/networks/"+url.PathEscape(port)+"/state")
				if err != nil {
					continue
				}
				var ps netState
				if json.Unmarshal(raw, &ps) == nil && ps.VLAN != nil && ps.VLAN.VID > 0 {
					info.UplinkPort, info.UplinkVLAN = port, ps.VLAN.VID
					break
				}
			}
		}
	}
	return info, nil
}

// netState is the part of GET /1.0/networks/<name>/state this package reads.
type netState struct {
	State  string `json:"state"`
	MTU    int    `json:"mtu"`
	Type   string `json:"type"`
	Bridge *struct {
		VLANFiltering bool     `json:"vlan_filtering"`
		UpperDevices  []string `json:"upper_devices"`
	} `json:"bridge"`
	VLAN *struct {
		LowerDevice string `json:"lower_device"`
		VID         int    `json:"vid"`
	} `json:"vlan"`
}

// isInstancePort reports whether a bridge port is an instance's own interface
// rather than an uplink.
func isInstancePort(name string) bool {
	for _, p := range []string{"veth", "tap", "macvtap", "vnet"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// AccessControl implements builder.AccessControlReporter: a vlan-mode host
// cannot firewall guests on bridges it does not manage.
func (b *Builder) AccessControl(team string) (bool, string) {
	if b.Config.NetworkMode() == NetworkModeVLAN {
		return false, vlanAccessReason
	}
	return true, ""
}

const vlanAccessReason = "this builder attaches guests to existing VLAN bridges, which LaForge cannot firewall; close access on the upstream switch or firewall"

// ServerLabel is this host's name for reports (its Incus server name, falling
// back to its API URL).
func (b *Builder) ServerLabel(ctx context.Context) string {
	if n := b.serverName(ctx); n != "" {
		return n
	}
	return b.Client.BaseURL
}

// BridgeState is bridgeState for the pool's cross-host check: the observed
// state, plus why a guest tagged with vlan (0 = untagged) must not attach to it
// ("" when it may).
func (b *Builder) BridgeState(ctx context.Context, name string, vlan int) (builder.NetworkBridgeState, string, error) {
	st, err := b.bridgeState(ctx, name, true)
	if err != nil {
		return builder.NetworkBridgeState{}, "", err
	}
	return builder.NetworkBridgeState{
			Bridge: name, VLAN: vlan, Exists: st.Exists, Managed: st.Managed,
			Up: st.Up, MTU: st.MTU, VLANFiltering: st.VLANFiltering,
			UplinkPort: st.UplinkPort, UplinkVLAN: st.UplinkVLAN,
		}, st.attachError(vlanSegment{Parent: name, VLAN: vlan}),
		nil
}

// vlanGuest resolves a guest's segment, its bridged NIC and its network-config.
func (b *Builder) vlanGuest(externalName, team string, gnet guestNet, address string) (vlanSegment, map[string]string, string, error) {
	seg, err := b.Config.VLANNetworks.resolve(gnet.name, team, gnet.cidr)
	if err != nil {
		return seg, nil, "", err
	}
	if address == "" {
		return seg, nil, "", fmt.Errorf("%w: %s has no address on network %q; vlan networking assigns every guest a static address, so give it a last_octet", builder.ErrPermanentConfig, externalName, gnet.name)
	}
	return seg, vlanNIC(seg, externalName), guestNetworkConfig(seg, guestMAC(externalName), address), nil
}

// The agent retries its network setup for ~30s before giving up and exiting, so
// the builder waits a little longer than that for a verdict.
var (
	vlanSettleTimeout = 45 * time.Second
	vlanPollInterval  = 2 * time.Second
)

// agentNetOKPath is the marker the agent writes once its static network is up.
const agentNetOKPath = "/run/laforge-net-ok"

// awaitAgentNetwork waits for a vlan-mode OCI container's agent to report its
// network setup: the marker file means success; the container stopping means the
// agent gave up (its one console line says why) and the deploy fails, rather
// than leaving someone to debug a container with no address.
func (b *Builder) awaitAgentNetwork(ctx context.Context, name string) error {
	deadline := time.Now().Add(vlanSettleTimeout)
	for {
		if _, err := b.Client.getRaw(ctx, "/1.0/instances/"+url.PathEscape(name)+"/files?path="+url.QueryEscape(agentNetOKPath)); err == nil {
			return nil
		}
		raw, err := b.Client.get(ctx, "/1.0/instances/"+url.PathEscape(name)+"/state")
		if err == nil {
			var st struct {
				Status string `json:"status"`
			}
			if json.Unmarshal(raw, &st) == nil && strings.EqualFold(st.Status, "stopped") {
				return fmt.Errorf("container %s network setup failed: %s", name, b.agentNetFailure(ctx, name))
			}
		}
		if time.Now().After(deadline) {
			// Still running with no verdict (an agent without network setup, or a
			// very slow boot): don't fail a container that may be fine; the
			// never-checked-in watchdog remains the backstop.
			slog.WarnContext(ctx, "Incus vlan container gave no network-setup verdict; continuing", "instance", name, "waited", vlanSettleTimeout)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(vlanPollInterval):
		}
	}
}

// agentNetFailure is the agent's failure line from the console log, or the log's
// tail when the line isn't there.
func (b *Builder) agentNetFailure(ctx context.Context, name string) string {
	data, err := b.Client.getRaw(ctx, "/1.0/instances/"+url.PathEscape(name)+"/console")
	if err != nil {
		return "the container stopped (console log unavailable: " + err.Error() + ")"
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "laforge-agent: network setup failed") {
			return strings.TrimSpace(lines[i])
		}
	}
	return "the container stopped: " + builder.TailBytes(data, 400)
}

// Segment is one mapping row resolved for one team: the bridge, the NIC tag
// (0 = untagged), and whether the bridge name is per-team. ok is false when the
// network has no mapping.
func (v VLANNetworks) Segment(network string, team int) (parent string, vlan int, templated, ok bool) {
	n, ok := v.Networks[network]
	if !ok {
		return "", 0, false, false
	}
	return n.parentFor(team), n.vlanFor(team), n.templated(), true
}
