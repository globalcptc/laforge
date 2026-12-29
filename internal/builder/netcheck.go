package builder

import "context"

// AccessControlReporter is implemented by a builder that can tell, before a
// task is queued, whether it is able to open/close a team's access at all. A
// builder that does not implement it is assumed able to. One that reports false
// still accepts OpenAccess (a no-op), but refuses CloseAccess, and the API,
// access reconciler and UI refuse a close up front with Reason instead of
// queuing a task that can only fail.
type AccessControlReporter interface {
	AccessControl(team string) (supported bool, reason string)
}

// Severity levels for a NetworkCheckFinding.
const (
	FindingError   = "error"
	FindingWarning = "warning"
	FindingInfo    = "info"
)

// NetworkCheckFinding is one result of a builder's site-network check (Incus
// vlan mode: every mapped bridge, on every host that serves a team using it).
// Errors fail a build before anything deploys; warnings are surfaced on the
// build; info is shown in the wizard only.
type NetworkCheckFinding struct {
	Severity string `json:"severity"`
	Host     string `json:"host,omitempty"`
	Network  string `json:"network,omitempty"`
	Team     int    `json:"team,omitempty"`
	Bridge   string `json:"bridge,omitempty"`
	Message  string `json:"message"`
}

// NetworkBridgeState is what a builder observed about one mapped bridge on one
// host, for the wizard's per-host by per-network grid.
type NetworkBridgeState struct {
	Host          string `json:"host"`
	Network       string `json:"network"`
	Teams         []int  `json:"teams"`
	Bridge        string `json:"bridge"`
	VLAN          int    `json:"vlan,omitempty"` // the tag set on the guest NIC, 0 = untagged
	Exists        bool   `json:"exists"`
	Managed       bool   `json:"managed"`
	Up            bool   `json:"up"`
	MTU           int    `json:"mtu,omitempty"`
	VLANFiltering bool   `json:"vlan_filtering"`
	UplinkPort    string `json:"uplink_port,omitempty"` // the bridge port carrying a VLAN, e.g. eno1.110
	UplinkVLAN    int    `json:"uplink_vlan,omitempty"` // that port's VID, 0 = not determinable
}

// NetworkCheckReport is a whole site-network check.
type NetworkCheckReport struct {
	Bridges  []NetworkBridgeState  `json:"bridges"`
	Findings []NetworkCheckFinding `json:"findings"`
}

// HasErrors reports whether any finding is an error.
func (r NetworkCheckReport) HasErrors() bool {
	for _, f := range r.Findings {
		if f.Severity == FindingError {
			return true
		}
	}
	return false
}

// SiteNetworkChecker is implemented by a builder that attaches guests to
// pre-existing site networks and can verify them: networks is the content
// networks the environment uses (nil = every listed network), teams the team
// count. ValidateNetworks is the static half -- every environment network
// (name -> content CIDR) is one the builder offers, with the same CIDR -- cheap
// and with no hoster calls.
type SiteNetworkChecker interface {
	ValidateNetworks(networks map[string]string) error
	CheckSiteNetworks(ctx context.Context, teams int, networks []string) (NetworkCheckReport, error)
}
