package incuspool

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	"github.com/globalcptc/laforge/internal/builder"
	"github.com/globalcptc/laforge/internal/builder/incus"
)

// vlanMapping is the pool's shared vlan mapping (every host carries the same
// one), and whether any host uses vlan mode at all.
func (p *Pool) vlanMapping() (incus.VLANNetworks, bool) {
	for _, h := range p.Hosts {
		if h.Config.NetworkMode() == incus.NetworkModeVLAN {
			return h.Config.VLANNetworks, true
		}
	}
	return incus.VLANNetworks{}, false
}

// AccessControl implements builder.AccessControlReporter for the team's host.
func (p *Pool) AccessControl(team string) (bool, string) {
	h, err := p.hostForTeam(team)
	if err != nil {
		return true, "" // routing errors surface on the real call
	}
	return h.AccessControl(team)
}

// ValidateNetworks implements builder.SiteNetworkChecker: when any host is in
// vlan mode, every network an environment uses must be one the builder offers,
// with the same CIDR.
func (p *Pool) ValidateNetworks(networks map[string]string) error {
	m, ok := p.vlanMapping()
	if !ok {
		return nil
	}
	if err := m.ValidateNetworks(networks); err != nil {
		return fmt.Errorf("%w: %v", builder.ErrPermanentConfig, err)
	}
	return nil
}

// CheckSiteNetworks implements builder.SiteNetworkChecker: the cross-host bridge
// consistency check. Each team lives on one host ((t-1) % N), so each mapped
// bridge is checked on exactly the hosts that serve a team using it, and the
// results are compared across hosts.
func (p *Pool) CheckSiteNetworks(ctx context.Context, teams int, networks []string) (builder.NetworkCheckReport, error) {
	var report builder.NetworkCheckReport
	m, ok := p.vlanMapping()
	if !ok || len(p.Hosts) == 0 {
		return report, nil
	}
	if networks == nil {
		for name := range m.Networks {
			networks = append(networks, name)
		}
	}
	networks = append([]string(nil), networks...)
	sort.Strings(networks)

	type key struct {
		host          int
		network, path string
		vlan          int
	}
	order := []key{}
	teamsOf := map[key][]int{}
	for _, name := range networks {
		for t := 1; t <= teams; t++ {
			hi := (t - 1) % len(p.Hosts)
			if p.Hosts[hi].Config.NetworkMode() != incus.NetworkModeVLAN {
				continue
			}
			parent, vlan, _, ok := m.Segment(name, t)
			if !ok {
				report.Findings = append(report.Findings, builder.NetworkCheckFinding{Severity: builder.FindingError, Network: name, Message: fmt.Sprintf("network %q has no vlan bridge mapping", name)})
				break
			}
			k := key{hi, name, parent, vlan}
			if _, seen := teamsOf[k]; !seen {
				order = append(order, k)
			}
			teamsOf[k] = append(teamsOf[k], t)
		}
	}

	labels := make([]string, len(p.Hosts))
	for i, h := range p.Hosts {
		labels[i] = h.ServerLabel(ctx)
	}
	type probe struct {
		host   int
		bridge string
		vlan   int
	}
	type probed struct {
		state     builder.NetworkBridgeState
		attachErr string
		err       error
	}
	cache := map[probe]probed{}

	// Per-bridge observations, for the cross-host comparison.
	type seenOn struct {
		host  string
		state builder.NetworkBridgeState
	}
	byBridge := map[string][]seenOn{} // untemplated bridge name -> per-host states
	// (host, VLAN ID) -> "network team N" owners. Per host: each host is its own
	// LAN, so the same VLAN on two hosts is two separate segments.
	type hostVID struct{ host, vid int }
	byVID := map[hostVID][]string{}
	for _, k := range order {
		h := p.Hosts[k.host]
		pk := probe{k.host, k.path, k.vlan}
		r, done := cache[pk]
		if !done {
			r.state, r.attachErr, r.err = h.BridgeState(ctx, k.path, k.vlan)
			cache[pk] = r
		}
		host := labels[k.host]
		tms := teamsOf[k]
		if r.err != nil {
			report.Findings = append(report.Findings, builder.NetworkCheckFinding{Severity: builder.FindingError, Host: host, Network: k.network, Bridge: k.path, Message: "could not read bridge: " + r.err.Error()})
			continue
		}
		st := r.state
		st.Host, st.Network, st.Teams = host, k.network, tms
		report.Bridges = append(report.Bridges, st)
		f := func(sev, msg string) {
			report.Findings = append(report.Findings, builder.NetworkCheckFinding{Severity: sev, Host: host, Network: k.network, Team: tms[0], Bridge: k.path, Message: msg})
		}
		if r.attachErr != "" {
			f(builder.FindingError, r.attachErr)
			continue
		}
		if st.MTU > 0 && !st.Up {
			f(builder.FindingWarning, fmt.Sprintf("bridge %s is down", k.path))
		}
		if row := m.Networks[k.network]; row.MTU > 0 && st.MTU > 0 && st.MTU < row.MTU {
			f(builder.FindingWarning, fmt.Sprintf("bridge %s has MTU %d, below the mapped guest MTU %d", k.path, st.MTU, row.MTU))
		}
		vid := k.vlan
		if vid == 0 {
			vid = st.UplinkVLAN
			if vid == 0 {
				f(builder.FindingInfo, fmt.Sprintf("bridge %s has no VLAN sub-interface port; its VLAN is set by the switch port, which LaForge cannot verify", k.path))
			}
		}
		if vid > 0 {
			for _, t := range tms {
				byVID[hostVID{k.host, vid}] = append(byVID[hostVID{k.host, vid}], fmt.Sprintf("network %q team %d", k.network, t))
			}
		}
		if _, _, templated, _ := m.Segment(k.network, 1); !templated {
			byBridge[k.network+"\x00"+k.path] = append(byBridge[k.network+"\x00"+k.path], seenOn{host, st})
		}
	}

	// A shared (untemplated) bridge is compared across hosts. Each host may be
	// its own LAN, so a different uplink VLAN is only a warning: it matters when
	// the hosts share a switch fabric, and is harmless when they don't.
	bridgeKeys := make([]string, 0, len(byBridge))
	for k := range byBridge {
		bridgeKeys = append(bridgeKeys, k)
	}
	sort.Strings(bridgeKeys)
	for _, bk := range bridgeKeys {
		obs := byBridge[bk]
		for _, o := range obs[1:] {
			first := obs[0]
			if first.state.UplinkVLAN > 0 && o.state.UplinkVLAN > 0 && first.state.UplinkVLAN != o.state.UplinkVLAN && first.state.VLAN == 0 {
				report.Findings = append(report.Findings, builder.NetworkCheckFinding{Severity: builder.FindingWarning, Host: o.host, Network: o.state.Network, Bridge: o.state.Bridge,
					Message: fmt.Sprintf("bridge %s is on VLAN %d (%s) on %s but VLAN %d (%s) on %s; fine if each host is its own LAN, wrong if they share a switch", o.state.Bridge, first.state.UplinkVLAN, first.state.UplinkPort, first.host, o.state.UplinkVLAN, o.state.UplinkPort, o.host)})
			}
			if first.state.MTU > 0 && o.state.MTU > 0 && first.state.MTU != o.state.MTU {
				report.Findings = append(report.Findings, builder.NetworkCheckFinding{Severity: builder.FindingWarning, Host: o.host, Network: o.state.Network, Bridge: o.state.Bridge,
					Message: fmt.Sprintf("bridge %s has MTU %d on %s but %d on %s", o.state.Bridge, first.state.MTU, first.host, o.state.MTU, o.host)})
			}
		}
	}

	// No two (network, team) pairs on one VLAN on the same host.
	vids := make([]hostVID, 0, len(byVID))
	for v := range byVID {
		vids = append(vids, v)
	}
	sort.Slice(vids, func(i, j int) bool {
		if vids[i].host != vids[j].host {
			return vids[i].host < vids[j].host
		}
		return vids[i].vid < vids[j].vid
	})
	for _, v := range vids {
		if owners := byVID[v]; len(owners) > 1 {
			report.Findings = append(report.Findings, builder.NetworkCheckFinding{Severity: builder.FindingError, Host: labels[v.host],
				Message: fmt.Sprintf("VLAN %d is shared by %s on this host; each team network on a host needs its own VLAN", v.vid, joinOwners(owners))})
		}
	}
	return report, nil
}

func joinOwners(o []string) string {
	if len(o) <= 3 {
		return fmt.Sprint(o)
	}
	return fmt.Sprint(o[:3]) + " and " + strconv.Itoa(len(o)-3) + " more"
}
