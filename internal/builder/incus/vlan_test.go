package incus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/globalcptc/laforge/internal/builder"
)

func testVLANNetworks() VLANNetworks {
	return VLANNetworks{
		DNSServers: []string{"10.200.0.53"},
		Networks: map[string]VLANNetwork{
			"corp": {CIDR: "10.0.1.0/24", Parent: "br-trunk", VLAN: 110, VLANStep: 100},
			"dmz":  {CIDR: "10.0.2.0/24", Parent: "br-trunk", VLAN: 120, VLANStep: 100, Gateway: "10.0.2.254", MTU: 9000},
			"vdi":  {CIDR: "10.0.9.0/24", Parent: "br-t{team}-vdi", DNSServers: []string{"10.0.9.10"}},
		},
	}
}

func TestVLANResolve(t *testing.T) {
	v := testVLANNetworks()
	seg, err := v.resolve("corp", "3", "10.0.1.0/24")
	if err != nil {
		t.Fatal(err)
	}
	if seg.Parent != "br-trunk" || seg.VLAN != 310 || seg.Gateway != "10.0.1.1" || seg.Prefix != 24 || seg.DNS[0] != "10.200.0.53" {
		t.Fatalf("corp team 3 = %+v", seg)
	}
	if seg.ref() != "vlan:br-trunk.310" {
		t.Fatalf("ref = %s", seg.ref())
	}
	seg, err = v.resolve("dmz", "1", "10.0.2.0/24")
	if err != nil || seg.Gateway != "10.0.2.254" || seg.MTU != 9000 {
		t.Fatalf("dmz = %+v, %v", seg, err)
	}
	seg, err = v.resolve("vdi", "7", "10.0.9.0/24")
	if err != nil || seg.Parent != "br-t7-vdi" || seg.VLAN != 0 || seg.DNS[0] != "10.0.9.10" || seg.ref() != "vlan:br-t7-vdi" {
		t.Fatalf("vdi = %+v, %v", seg, err)
	}
	if _, err := v.resolve("missing", "1", "10.0.0.0/24"); !errors.Is(err, builder.ErrPermanentConfig) {
		t.Fatalf("unmapped network error = %v", err)
	}
	// The content CIDR must match the builder's: guests are addressed from the
	// builder's, so a mismatch would put them outside the site subnet.
	if _, err := v.resolve("dmz", "1", "10.0.5.0/24"); !errors.Is(err, builder.ErrPermanentConfig) || !strings.Contains(err.Error(), "doesn't match") {
		t.Fatalf("content CIDR mismatch: %v", err)
	}
	// No content CIDR (a spec without one): the builder's is used.
	if seg, err := v.resolve("corp", "1", ""); err != nil || seg.Gateway != "10.0.1.1" || seg.Prefix != 24 {
		t.Fatalf("corp without a content CIDR = %+v, %v", seg, err)
	}
}

func TestVLANValidate(t *testing.T) {
	if err := testVLANNetworks().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]VLANNetworks{
		"empty":           {},
		"no cidr":         {Networks: map[string]VLANNetwork{"a": {Parent: "br0"}}},
		"bad cidr":        {Networks: map[string]VLANNetwork{"a": {CIDR: "10.0.1.0", Parent: "br0"}}},
		"host bits":       {Networks: map[string]VLANNetwork{"a": {CIDR: "10.0.1.5/24", Parent: "br0"}}},
		"too small":       {Networks: map[string]VLANNetwork{"a": {CIDR: "10.0.1.0/31", Parent: "br0"}}},
		"no parent":       {Networks: map[string]VLANNetwork{"a": {CIDR: "10.0.1.0/24", VLAN: 5}}},
		"bad vlan":        {Networks: map[string]VLANNetwork{"a": {CIDR: "10.0.1.0/24", Parent: "br0", VLAN: 5000}}},
		"step no tag":     {Networks: map[string]VLANNetwork{"a": {CIDR: "10.0.1.0/24", Parent: "br0", VLANStep: 10}}},
		"bad gateway":     {Networks: map[string]VLANNetwork{"a": {CIDR: "10.0.1.0/24", Parent: "br0", Gateway: "nope"}}},
		"gateway outside": {Networks: map[string]VLANNetwork{"a": {CIDR: "10.0.1.0/24", Parent: "br0", Gateway: "10.0.2.1"}}},
		"bad dns":         {DNSServers: []string{"x"}, Networks: map[string]VLANNetwork{"a": {CIDR: "10.0.1.0/24", Parent: "br0"}}},
		"bad mtu":         {Networks: map[string]VLANNetwork{"a": {CIDR: "10.0.1.0/24", Parent: "br0", MTU: 100}}},
		"bad parent":      {Networks: map[string]VLANNetwork{"a": {CIDR: "10.0.1.0/24", Parent: "br {x}"}}},
	} {
		if err := v.Validate(); err == nil {
			t.Errorf("%s: expected a validation error", name)
		}
	}
}

func TestVLANValidateTeams(t *testing.T) {
	v := testVLANNetworks()
	if err := v.ValidateTeams(10); err != nil {
		t.Fatalf("distinct segments rejected: %v", err)
	}
	// corp team 2 = 210 collides with nothing; step 10 makes corp team 2 = 120 = dmz team 1.
	v.Networks["corp"] = VLANNetwork{Parent: "br-trunk", VLAN: 110, VLANStep: 10}
	if err := v.ValidateTeams(2); err == nil || !strings.Contains(err.Error(), "both resolve") {
		t.Fatalf("shared segment not caught: %v", err)
	}
	// One untemplated, untagged bridge for every team.
	shared := VLANNetworks{Networks: map[string]VLANNetwork{"corp": {Parent: "br-corp"}}}
	if err := shared.ValidateTeams(1); err != nil {
		t.Fatalf("one team on one bridge is fine: %v", err)
	}
	if err := shared.ValidateTeams(2); err == nil {
		t.Fatal("two teams on one untagged bridge not caught")
	}
	if err := (VLANNetworks{Networks: map[string]VLANNetwork{"a": {Parent: "br0", VLAN: 4000, VLANStep: 100}}}).ValidateTeams(3); err == nil {
		t.Fatal("vlan past 4094 not caught")
	}
}

// TestVLANValidateNetworks: an environment may only use the builder's networks,
// and each with the builder's CIDR (normalised, so 10.0.1.0/24 == 10.0.1.0/24).
func TestVLANValidateNetworks(t *testing.T) {
	v := testVLANNetworks()
	if err := v.ValidateNetworks(map[string]string{"corp": "10.0.1.0/24", "dmz": "10.0.2.0/24"}); err != nil {
		t.Fatalf("matching networks rejected: %v", err)
	}
	err := v.ValidateNetworks(map[string]string{"corp": "10.0.1.0/24", "lab": "10.0.7.0/24", "dmz": "10.0.3.0/24"})
	if err == nil || !strings.Contains(err.Error(), "lab") || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("network the builder doesn't offer not reported: %v", err)
	}
	if !strings.Contains(err.Error(), "dmz (content 10.0.3.0/24, builder 10.0.2.0/24)") {
		t.Fatalf("CIDR mismatch not reported: %v", err)
	}
}

func TestGuestNetworkConfigAndEnv(t *testing.T) {
	seg := vlanSegment{Parent: "br-trunk", VLAN: 110, Gateway: "10.0.1.1", DNS: []string{"10.200.0.53", "1.1.1.1"}, MTU: 1400, Prefix: 24}
	cfg := guestNetworkConfig(seg, "00:16:3e:aa:bb:cc", "10.0.1.11")
	for _, want := range []string{"version: 1", `mac_address: "00:16:3e:aa:bb:cc"`, "mtu: 1400", "type: static", "address: 10.0.1.11/24", "gateway: 10.0.1.1", `dns_nameservers: ["10.200.0.53", "1.1.1.1"]`} {
		if !strings.Contains(cfg, want) {
			t.Errorf("network-config missing %q:\n%s", want, cfg)
		}
	}
	env := agentNetworkEnv(seg, "10.0.1.20")
	if env["LAFORGE_NET_ADDRESS"] != "10.0.1.20/24" || env["LAFORGE_NET_GATEWAY"] != "10.0.1.1" || env["LAFORGE_NET_DNS"] != "10.200.0.53,1.1.1.1" || env["LAFORGE_NET_MTU"] != "1400" || env["LAFORGE_NET_IFACE"] != "eth0" {
		t.Fatalf("agent env = %v", env)
	}
	nic := vlanNIC(seg, "ext-1")
	if nic["nictype"] != "bridged" || nic["parent"] != "br-trunk" || nic["vlan"] != "110" || nic["hwaddr"] != guestMAC("ext-1") || nic["network"] != "" {
		t.Fatalf("nic = %v", nic)
	}
	if guestMAC("ext-1") == guestMAC("ext-2") || !strings.HasPrefix(guestMAC("ext-1"), "00:16:3e:") {
		t.Fatalf("mac = %s / %s", guestMAC("ext-1"), guestMAC("ext-2"))
	}
}

// fakeBridges serves the network read endpoints the vlan code uses.
func fakeBridges(t *testing.T, nets map[string]string, states map[string]string, other func(w http.ResponseWriter, r *http.Request) bool) *Client {
	return bridgeTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if other != nil && other(w, r) {
			return
		}
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/1.0/networks/") {
			rest := strings.TrimPrefix(r.URL.Path, "/1.0/networks/")
			if name, ok := strings.CutSuffix(rest, "/state"); ok {
				if st, ok := states[name]; ok {
					bridgeReply(w, json.RawMessage(st))
					return
				}
			} else if n, ok := nets[rest]; ok {
				bridgeReply(w, json.RawMessage(n))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": "Network not found", "error_code": 404})
			return
		}
		if r.Method == "GET" && r.URL.Path == "/1.0" {
			bridgeReply(w, map[string]any{"environment": map[string]string{"server_name": "node1"}})
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL)
		http.Error(w, "unexpected", 500)
	})
}

func vlanBuilder(c *Client) *Builder {
	c.OperationTimeout = 5 * time.Second
	return New(c, Config{NetworkType: NetworkModeVLAN, VLANNetworks: testVLANNetworks(), Sizes: map[string]SizeSpec{"small": {CPU: "1"}}, Images: map[string]ImageRef{"ubuntu": {Alias: "ubuntu"}, "windows": {Alias: "win", VM: true}}})
}

func TestDeployVLANNetwork(t *testing.T) {
	trunk := `{"type":"bridge","managed":false,"config":{}}`
	trunkState := `{"state":"up","mtu":1500,"bridge":{"vlan_filtering":true,"upper_devices":["eno1"]}}`
	for _, tc := range []struct {
		name          string
		nets, states  map[string]string
		network       string
		cidr          string // content CIDR; empty = 10.0.1.0/24 (corp's)
		wantRef       string
		wantErr       string
		wantPermanent bool
	}{
		{name: "trunk ok", nets: map[string]string{"br-trunk": trunk}, states: map[string]string{"br-trunk": trunkState}, network: "corp", wantRef: "vlan:br-trunk.210"},
		{name: "missing bridge retries", network: "corp", wantErr: "does not exist"},
		{name: "managed with address", nets: map[string]string{"br-trunk": `{"type":"bridge","managed":true,"config":{"ipv4.address":"10.9.0.1/24"}}`}, network: "corp", wantErr: "own address", wantPermanent: true},
		{name: "no vlan filtering", nets: map[string]string{"br-trunk": trunk}, states: map[string]string{"br-trunk": `{"state":"up","mtu":1500,"bridge":{"vlan_filtering":false}}`}, network: "corp", wantErr: "VLAN filtering off", wantPermanent: true},
		{name: "untagged per-team bridge", nets: map[string]string{"br-t2-vdi": trunk}, states: map[string]string{"br-t2-vdi": `{"state":"up","mtu":1500,"bridge":{"vlan_filtering":false}}`}, network: "vdi", cidr: "10.0.9.0/24", wantRef: "vlan:br-t2-vdi"},
		{name: "network the builder doesn't offer", network: "lab", wantErr: "not available on this builder", wantPermanent: true},
		{name: "content CIDR differs from the site", nets: map[string]string{"br-trunk": trunk}, states: map[string]string{"br-trunk": trunkState}, network: "corp", cidr: "10.0.50.0/24", wantErr: "doesn't match", wantPermanent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fakeBridges(t, tc.nets, tc.states, func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != "GET" {
					t.Errorf("vlan DeployNetwork must not change anything: %s %s", r.Method, r.URL)
					http.Error(w, "no", 500)
					return true
				}
				return false
			})
			cidr := tc.cidr
			if cidr == "" {
				cidr = "10.0.1.0/24"
			}
			ref, err := vlanBuilder(c).DeployNetwork(context.Background(), builder.NetworkSpec{Name: tc.network, Team: "2", CIDR: cidr, ExternalName: "x"})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				if errors.Is(err, builder.ErrPermanentConfig) != tc.wantPermanent {
					t.Fatalf("permanent = %v, want %v (%v)", errors.Is(err, builder.ErrPermanentConfig), tc.wantPermanent, err)
				}
				return
			}
			if err != nil || ref != tc.wantRef {
				t.Fatalf("ref %q err %v, want %q", ref, err, tc.wantRef)
			}
		})
	}
}

func TestDestroyVLANNetworkTouchesNothing(t *testing.T) {
	c := bridgeTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("DestroyNetwork on a site bridge made a request: %s %s", r.Method, r.URL)
	})
	// Even a builder no longer in vlan mode must not delete a site bridge.
	for _, mode := range []string{NetworkModeVLAN, "bridge"} {
		if err := New(c, Config{NetworkType: mode}).DestroyNetwork(context.Background(), "1", "vlan:br-trunk.110"); err != nil {
			t.Fatal(err)
		}
	}
}

// instanceRecorder fakes instance creation and start, recording the create body.
type instanceRecorder struct {
	mu      sync.Mutex
	creates []map[string]any
	volumes int
	status  string // what GET .../state reports
	marker  bool   // whether the agent's success marker exists
	console string
}

func (rec *instanceRecorder) handle(w http.ResponseWriter, r *http.Request) bool {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	switch {
	case r.Method == "GET" && r.URL.Path == "/1.0/operations":
		bridgeReply(w, map[string]any{})
	case r.Method == "POST" && r.URL.Path == "/1.0/instances":
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		rec.creates = append(rec.creates, body)
		bridgeReply(w, nil)
	case r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/state"):
		bridgeReply(w, nil)
	case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/state") && strings.HasPrefix(r.URL.Path, "/1.0/instances/"):
		bridgeReply(w, map[string]string{"status": rec.status})
	case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/files"):
		if rec.marker {
			w.Write(nil)
		} else {
			http.Error(w, "not found", http.StatusNotFound)
		}
	case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/console"):
		w.Write([]byte(rec.console))
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/1.0/instances/"):
		bridgeReply(w, map[string]any{"config": map[string]string{}})
	case strings.Contains(r.URL.Path, "/storage-pools/"):
		rec.volumes++
		bridgeReply(w, nil)
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/files"):
		bridgeReply(w, nil)
	case r.Method == "PATCH" && strings.HasPrefix(r.URL.Path, "/1.0/instances/"):
		bridgeReply(w, nil)
	default:
		return false
	}
	return true
}

func TestDeployHostOnVLAN(t *testing.T) {
	rec := &instanceRecorder{status: "Running"}
	c := fakeBridges(t, nil, nil, rec.handle)
	b := vlanBuilder(c)
	_, err := b.DeployHost(context.Background(), builder.HostSpec{
		ExternalName: "ext-web", DisplayName: "web", Team: "1", Network: "net-ext", NetworkDisplayName: "t1corp",
		NetworkName: "corp", NetworkCIDR: "10.0.1.0/24", Address: "10.0.1.11", OS: "ubuntu", Size: "small",
		AgentDownloadURL: "https://gw/agent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.creates) != 1 {
		t.Fatalf("creates = %d", len(rec.creates))
	}
	body := rec.creates[0]
	eth0 := body["devices"].(map[string]any)["eth0"].(map[string]any)
	if eth0["nictype"] != "bridged" || eth0["parent"] != "br-trunk" || eth0["vlan"] != "110" || eth0["hwaddr"] != guestMAC("ext-web") || eth0["network"] != nil || eth0["ipv4.address"] != nil {
		t.Fatalf("eth0 = %v", eth0)
	}
	cfg := body["config"].(map[string]any)
	nc, _ := cfg["cloud-init.network-config"].(string)
	if !strings.Contains(nc, "address: 10.0.1.11/24") || !strings.Contains(nc, "gateway: 10.0.1.1") {
		t.Fatalf("network-config = %q", nc)
	}

	// No address: refused permanently, nothing created.
	_, err = b.DeployHost(context.Background(), builder.HostSpec{ExternalName: "ext-x", Team: "1", Network: "n", NetworkName: "corp", NetworkCIDR: "10.0.1.0/24", OS: "ubuntu", Size: "small"})
	if !errors.Is(err, builder.ErrPermanentConfig) || len(rec.creates) != 1 {
		t.Fatalf("no-address host: err %v, creates %d", err, len(rec.creates))
	}
}

func TestDeployWindowsOnVLANAlwaysGetsConfigDrive(t *testing.T) {
	rec := &instanceRecorder{status: "Running"}
	c := fakeBridges(t, nil, nil, rec.handle)
	_, err := vlanBuilder(c).DeployHost(context.Background(), builder.HostSpec{
		ExternalName: "ext-dc", Team: "1", Network: "n", NetworkName: "dmz", NetworkCIDR: "10.0.2.0/24",
		Address: "10.0.2.10", OS: "windows", Size: "small", // no agent delivery
	})
	if err != nil {
		t.Fatal(err)
	}
	devices := rec.creates[0]["devices"].(map[string]any)
	if _, ok := devices["cidata"]; !ok || rec.volumes == 0 {
		t.Fatalf("windows vlan host without agent delivery got no config drive: %v", devices)
	}
	if _, ok := rec.creates[0]["config"].(map[string]any)["cloud-init.network-config"]; ok {
		t.Fatal("ISO-path host should carry network-config on the drive, not the lxd socket")
	}
}

func TestDeployOCIContainerOnVLAN(t *testing.T) {
	oldTimeout, oldPoll := vlanSettleTimeout, vlanPollInterval
	vlanSettleTimeout, vlanPollInterval = 200*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { vlanSettleTimeout, vlanPollInterval = oldTimeout, oldPoll })
	spec := builder.ContainerSpec{
		ExternalName: "ext-app", Team: "2", Network: "n", NetworkName: "corp", NetworkCIDR: "10.0.1.0/24",
		Address: "10.0.1.20", Image: "nginx:alpine", Size: "small", AgentBinary: []byte("agent"),
	}

	t.Run("no agent is refused", func(t *testing.T) {
		rec := &instanceRecorder{}
		s := spec
		s.AgentBinary = nil
		_, err := vlanBuilder(fakeBridges(t, nil, nil, rec.handle)).DeployContainer(context.Background(), s)
		if !errors.Is(err, builder.ErrPermanentConfig) || len(rec.creates) != 0 {
			t.Fatalf("err %v creates %d", err, len(rec.creates))
		}
	})
	t.Run("agent marker means success", func(t *testing.T) {
		rec := &instanceRecorder{status: "Running", marker: true}
		_, err := vlanBuilder(fakeBridges(t, nil, nil, rec.handle)).DeployContainer(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		cfg := rec.creates[0]["config"].(map[string]any)
		if cfg["environment.LAFORGE_NET_ADDRESS"] != "10.0.1.20/24" || cfg["environment.LAFORGE_NET_GATEWAY"] != "10.0.1.1" || cfg["environment.LAFORGE_NET_DNS"] != "10.200.0.53" {
			t.Fatalf("agent network env = %v", cfg)
		}
		eth0 := rec.creates[0]["devices"].(map[string]any)["eth0"].(map[string]any)
		if eth0["parent"] != "br-trunk" || eth0["vlan"] != "210" {
			t.Fatalf("eth0 = %v", eth0)
		}
	})
	t.Run("stopped container fails with the agent's line", func(t *testing.T) {
		rec := &instanceRecorder{status: "Stopped", console: "boot\nlaforge-agent: network setup failed: route: default via 10.0.1.1: Network is unreachable\n"}
		_, err := vlanBuilder(fakeBridges(t, nil, nil, rec.handle)).DeployContainer(context.Background(), spec)
		if err == nil || !strings.Contains(err.Error(), "network setup failed: route") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestVLANAccessAndNetworkAccess(t *testing.T) {
	c := bridgeTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("vlan access must not touch the hoster: %s %s", r.Method, r.URL)
	})
	b := New(c, Config{NetworkType: NetworkModeVLAN})
	if err := b.CloseAccess(context.Background(), "1"); !errors.Is(err, builder.ErrPermanentConfig) {
		t.Fatalf("close = %v", err)
	}
	if err := b.OpenAccess(context.Background(), "1"); err != nil {
		t.Fatalf("open = %v", err)
	}
	if ok, reason := b.AccessControl("1"); ok || reason == "" {
		t.Fatalf("AccessControl = %v %q", ok, reason)
	}
	if ok, _ := New(c, Config{NetworkType: "bridge"}).AccessControl("1"); !ok {
		t.Fatal("bridge mode reports no access control")
	}
	if err := b.ConfigureNetworkAccess(context.Background(), "1", []builder.NetworkAccess{{ExternalName: "x", CIDR: "10.0.1.0/24"}}); err != nil {
		t.Fatalf("network access = %v", err)
	}
	if _, err := b.ConfigureExternalAccess(context.Background(), "1", nil); !errors.Is(err, builder.ErrPermanentConfig) {
		t.Fatalf("external access = %v", err)
	}
}

func TestBridgeStateReadsUplinkVLAN(t *testing.T) {
	c := fakeBridges(t,
		map[string]string{"br-corp": `{"type":"bridge","managed":false,"config":{}}`},
		map[string]string{
			"br-corp":  `{"state":"up","mtu":1500,"bridge":{"vlan_filtering":false,"upper_devices":["veth123","eno1.110"]}}`,
			"eno1.110": `{"state":"up","mtu":1500,"vlan":{"lower_device":"eno1","vid":110}}`,
		}, func(w http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.Path, "veth") {
				t.Errorf("instance veth was probed: %s", r.URL)
			}
			return false
		})
	st, attach, err := vlanBuilder(c).BridgeState(context.Background(), "br-corp", 0)
	if err != nil || attach != "" {
		t.Fatalf("err %v attach %q", err, attach)
	}
	if !st.Exists || !st.Up || st.UplinkPort != "eno1.110" || st.UplinkVLAN != 110 || st.MTU != 1500 {
		t.Fatalf("state = %+v", st)
	}
}

// TestVLANValidateTeamsOnHosts: each host is its own LAN, so every team can use
// the same untagged bridge name (ct-corp) as long as no two teams share a host.
// Team t is on host (t-1) % hosts.
func TestVLANValidateTeamsOnHosts(t *testing.T) {
	site := VLANNetworks{Networks: map[string]VLANNetwork{
		"corp": {CIDR: "10.0.1.0/24", Parent: "ct-corp"},
		"dmz":  {CIDR: "10.0.2.0/24", Parent: "ct-dmz"},
	}}
	if err := site.ValidateTeamsOnHosts(10, 10); err != nil {
		t.Fatalf("10 teams on 10 hosts, same bridges on each: %v", err)
	}
	err := site.ValidateTeamsOnHosts(11, 10)
	if err == nil || !strings.Contains(err.Error(), "team 1") || !strings.Contains(err.Error(), "team 11") || !strings.Contains(err.Error(), "host 1") {
		t.Fatalf("team 11 sharing host 1 with team 1 = %v", err)
	}
	// One host (a single Incus builder): every team is on it.
	if err := site.ValidateTeams(2); err == nil {
		t.Fatal("two teams on one host's untagged bridge not caught")
	}
}
