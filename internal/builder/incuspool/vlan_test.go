package incuspool

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/globalcptc/laforge/internal/builder"
	"github.com/globalcptc/laforge/internal/builder/incus"
)

// fakeVLANHost is one Incus host serving its own interfaces: nets is
// GET /1.0/networks/<name>, states is GET /1.0/networks/<name>/state.
func fakeVLANHost(t *testing.T, server string, nets, states map[string]string, mapping incus.VLANNetworks) *incus.Builder {
	t.Helper()
	reply := func(w http.ResponseWriter, md any) {
		json.NewEncoder(w).Encode(map[string]any{"type": "sync", "status_code": 200, "metadata": md})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/1.0" {
			reply(w, map[string]any{"environment": map[string]string{"server_name": server}})
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/1.0/networks/")
		if name, ok := strings.CutSuffix(rest, "/state"); ok {
			if st, ok := states[name]; ok {
				reply(w, json.RawMessage(st))
				return
			}
		} else if n, ok := nets[rest]; ok {
			reply(w, json.RawMessage(n))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": "not found", "error_code": 404})
	}))
	t.Cleanup(srv.Close)
	return incus.New(&incus.Client{BaseURL: srv.URL, HTTPClient: srv.Client()}, incus.Config{NetworkType: incus.NetworkModeVLAN, VLANNetworks: mapping})
}

const unmanagedBridge = `{"type":"bridge","managed":false,"config":{}}`

func perVLANBridgeState(port string) string {
	return `{"state":"up","mtu":1500,"bridge":{"vlan_filtering":false,"upper_devices":["veth1","` + port + `"]}}`
}

func vidState(vid string) string {
	return `{"state":"up","mtu":1500,"vlan":{"lower_device":"eno1","vid":` + vid + `}}`
}

func findingsWith(r builder.NetworkCheckReport, sev, substr string) []builder.NetworkCheckFinding {
	var out []builder.NetworkCheckFinding
	for _, f := range r.Findings {
		if f.Severity == sev && strings.Contains(f.Message, substr) {
			out = append(out, f)
		}
	}
	return out
}

func TestCheckSiteNetworksCrossHost(t *testing.T) {
	// Per-team bridges: br-t{team}-corp, each on its own uplink VLAN, only on the
	// host that serves that team.
	mapping := incus.VLANNetworks{Networks: map[string]incus.VLANNetwork{
		"corp": {Parent: "br-t{team}-corp"},
		"mgmt": {Parent: "br-mgmt"},
	}}
	// Host 1 serves teams 1 and 3; host 2 serves team 2. On host 1, team 3's
	// bridge is wired to VLAN 101 -- team 1's, on the same host.
	h1 := fakeVLANHost(t, "node1", map[string]string{"br-t1-corp": unmanagedBridge, "br-t3-corp": unmanagedBridge, "br-mgmt": unmanagedBridge},
		map[string]string{
			"br-t1-corp": perVLANBridgeState("eno1.101"), "eno1.101": vidState("101"),
			"br-t3-corp": perVLANBridgeState("eno1.101"),
			"br-mgmt": perVLANBridgeState("eno1.900"), "eno1.900": vidState("900"),
		}, mapping)
	// Host 2: team 2's bridge is also on VLAN 101, but host 2 is its own LAN, so
	// that's a separate segment. br-mgmt is on a different uplink VLAN than on
	// host 1.
	h2 := fakeVLANHost(t, "node2", map[string]string{"br-t2-corp": unmanagedBridge, "br-mgmt": unmanagedBridge},
		map[string]string{
			"br-t2-corp": perVLANBridgeState("eno1.101"), "eno1.101": vidState("101"),
			"br-mgmt": perVLANBridgeState("eno1.901"), "eno1.901": vidState("901"),
		}, mapping)
	p := New([]*incus.Builder{h1, h2}, nil)

	report, err := p.CheckSiteNetworks(context.Background(), 3, []string{"corp"})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Bridges) != 3 {
		t.Fatalf("bridges = %+v", report.Bridges)
	}
	// Teams 1 and 3 share VLAN 101 on node1: an error, attributed to node1 only.
	// Team 2 on VLAN 101 on node2 is not part of it.
	got := findingsWith(report, builder.FindingError, "VLAN 101 is shared")
	if len(got) != 1 || got[0].Host != "node1" || strings.Contains(got[0].Message, "team 2") {
		t.Fatalf("teams 1 and 3 on VLAN 101 on one host = %+v", report.Findings)
	}

	// A shared bridge on a different uplink VLAN per host is only a warning:
	// fine when each host is its own LAN.
	report, err = p.CheckSiteNetworks(context.Background(), 2, []string{"mgmt"})
	if err != nil {
		t.Fatal(err)
	}
	if got := findingsWith(report, builder.FindingWarning, "fine if each host is its own LAN"); len(got) != 1 || report.HasErrors() {
		t.Fatalf("br-mgmt uplink mismatch not caught: %+v", report.Findings)
	}
}

func TestCheckSiteNetworksMissingAndUnverifiable(t *testing.T) {
	mapping := incus.VLANNetworks{Networks: map[string]incus.VLANNetwork{
		"corp": {Parent: "br-trunk", VLAN: 110, VLANStep: 100},
		"dmz":  {Parent: "br-dmz-t{team}"},
	}}
	h1 := fakeVLANHost(t, "node1",
		map[string]string{"br-trunk": unmanagedBridge, "br-dmz-t1": unmanagedBridge},
		map[string]string{
			"br-trunk":  `{"state":"up","mtu":9000,"bridge":{"vlan_filtering":true,"upper_devices":["bond0"]}}`,
			"br-dmz-t1": `{"state":"down","mtu":1500,"bridge":{"vlan_filtering":false,"upper_devices":["eno2"]}}`,
		}, mapping)
	// Host 2 lacks br-trunk entirely, and has VLAN filtering off on nothing.
	h2 := fakeVLANHost(t, "node2", map[string]string{"br-dmz-t2": unmanagedBridge},
		map[string]string{"br-dmz-t2": `{"state":"up","mtu":1500,"bridge":{"vlan_filtering":false,"upper_devices":["eno2"]}}`}, mapping)
	p := New([]*incus.Builder{h1, h2}, nil)
	report, err := p.CheckSiteNetworks(context.Background(), 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	missing := findingsWith(report, builder.FindingError, "br-trunk does not exist")
	if len(missing) != 1 || missing[0].Host != "node2" || missing[0].Team != 2 {
		t.Fatalf("missing bridge on node2 not reported: %+v", report.Findings)
	}
	if len(findingsWith(report, builder.FindingWarning, "br-dmz-t1 is down")) != 1 {
		t.Fatalf("link down not warned: %+v", report.Findings)
	}
	if len(findingsWith(report, builder.FindingInfo, "set by the switch port")) != 2 {
		t.Fatalf("unverifiable access-port VLANs not noted: %+v", report.Findings)
	}
	if !report.HasErrors() {
		t.Fatal("HasErrors = false")
	}
}

func TestPoolVLANValidation(t *testing.T) {
	mapping := incus.VLANNetworks{Networks: map[string]incus.VLANNetwork{"corp": {Parent: "br-corp"}}}
	h := fakeVLANHost(t, "node1", nil, nil, mapping)
	p := New([]*incus.Builder{h, h}, nil)
	// Every host is its own LAN: teams 1 and 2 are on different hosts, so both
	// use br-corp untagged. Team 3 shares host 1 with team 1, and one untagged
	// bridge can't carry two teams.
	if err := p.ValidateTeamCount(2); err != nil {
		t.Fatalf("one team per host on the same bridge name: %v", err)
	}
	if err := p.ValidateTeamCount(3); !errors.Is(err, builder.ErrPermanentConfig) || !strings.Contains(err.Error(), "host 1") {
		t.Fatalf("two teams on one bridge on host 1 = %v", err)
	}
	p.Hosts[0].Config.VLANNetworks = incus.VLANNetworks{Networks: map[string]incus.VLANNetwork{"corp": {Parent: "br-trunk", VLAN: 10, VLANStep: 1}}}
	p.Hosts[1].Config.VLANNetworks = p.Hosts[0].Config.VLANNetworks
	if err := p.ValidateTeamCount(5); err != nil {
		t.Fatalf("stepped VLANs on 2 hosts for 5 teams: %v", err)
	}
	if err := p.ValidateNetworks(map[string]string{"corp": "", "dmz": "10.0.2.0/24"}); !errors.Is(err, builder.ErrPermanentConfig) || !strings.Contains(err.Error(), "dmz") {
		t.Fatalf("network the builder doesn't offer = %v", err)
	}
	if ok, reason := p.AccessControl("3"); ok || reason == "" {
		t.Fatalf("AccessControl = %v %q", ok, reason)
	}
}
