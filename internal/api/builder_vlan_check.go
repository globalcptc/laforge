package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/globalcptc/laforge/internal/builder"
	"github.com/globalcptc/laforge/internal/builderconfig"
	"github.com/globalcptc/laforge/internal/db"
)

// vlanCheckRequest is the wizard's Check Bridges: a builder config as it would
// be saved (so bridges can be re-mapped and checked before saving), the team
// count to check for, and optionally an environment's networks (name -> CIDR)
// to check against the builder's list.
type vlanCheckRequest struct {
	Config   builderConfigRequest `json:"config"`
	Teams    int                  `json:"teams"`
	Networks map[string]string    `json:"networks,omitempty"`
}

// handleVLANCheck runs the cross-host bridge check (builder.SiteNetworkChecker)
// against every vlan host in the submitted config. Static mapping errors (a
// shared segment, a VLAN out of range, an unmapped network) come back as error
// findings rather than a 400, so the wizard shows them in the same grid.
func (s *Server) handleVLANCheck(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireInstanceAdmin(r.Context(), r); err != nil {
		writeAuthError(w, err)
		return
	}
	var req vlanCheckRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Teams < 1 {
		req.Teams = 1
	}
	if req.Teams > 500 {
		writeError(w, http.StatusBadRequest, errors.New("teams must be 500 or fewer"))
		return
	}
	params, err := req.Config.validate(s.Pool)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	b, err := builderconfig.Resolve(s.Pool, paramsRow(params))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	checker, ok := b.(builder.SiteNetworkChecker)
	if !ok {
		writeError(w, http.StatusBadRequest, errors.New("this builder has no vlan hosts to check"))
		return
	}
	var report builder.NetworkCheckReport
	staticErr := func(err error) {
		report.Findings = append(report.Findings, builder.NetworkCheckFinding{Severity: builder.FindingError, Message: err.Error()})
	}
	if req.Networks != nil {
		if err := checker.ValidateNetworks(req.Networks); err != nil {
			staticErr(err)
		}
	}
	if tc, ok := b.(interface{ ValidateTeamCount(int) error }); ok {
		if err := tc.ValidateTeamCount(req.Teams); err != nil {
			staticErr(err)
		}
	}
	var names []string
	for n := range req.Networks {
		names = append(names, n)
	}
	live, err := checker.CheckSiteNetworks(r.Context(), req.Teams, names)
	if err != nil {
		writeError(w, statusUpstreamFailed, err)
		return
	}
	report.Bridges = live.Bridges
	report.Findings = append(report.Findings, live.Findings...)
	if report.Bridges == nil {
		report.Bridges = []builder.NetworkBridgeState{}
	}
	if report.Findings == nil {
		report.Findings = []builder.NetworkCheckFinding{}
	}
	writeJSON(w, http.StatusOK, report)
}

// contentNetworkUse is one environment that places hosts on a network.
type contentNetworkUse struct {
	Repository      string `json:"repository"`
	Branch          string `json:"branch"`
	Environment     string `json:"environment"`
	EnvironmentPath string `json:"environment_path"`
	Teams           int32  `json:"teams"`
	// CIDR is the network's CIDR in this environment's revision.
	CIDR string `json:"cidr"`
}

// contentNetwork is one content network name, with every CIDR it's declared
// with (they can differ per repository or branch) and the environments that
// use it.
type contentNetwork struct {
	Name         string              `json:"name"`
	CIDRs        []string            `json:"cidrs"`
	Environments []contentNetworkUse `json:"environments"`
}

type contentNetworksResponse struct {
	Networks []contentNetwork `json:"networks"`
}

// handleListContentNetworks lists the content networks the environments in
// the content repos use (GET /content-networks), from the newest ingested
// revision of each repository branch. Network names come from the content, not
// from a builder, so the wizard's VLAN Networks card can suggest them for any
// builder, new or saved. Instance admins only, like the wizard: it names
// repositories and branches across the instance.
func (s *Server) handleListContentNetworks(w http.ResponseWriter, r *http.Request) {
	if _, err := s.requireInstanceAdmin(r.Context(), r); err != nil {
		writeAuthError(w, err)
		return
	}
	rows, err := s.Queries.ListContentNetworks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, groupContentNetworks(rows))
}

// groupContentNetworks folds the per-(environment, network) rows, which come
// ordered by network name, into one entry per network.
func groupContentNetworks(rows []db.ListContentNetworksRow) contentNetworksResponse {
	out := contentNetworksResponse{Networks: []contentNetwork{}}
	for _, row := range rows {
		n := len(out.Networks)
		if n == 0 || out.Networks[n-1].Name != row.NetworkName {
			out.Networks = append(out.Networks, contentNetwork{Name: row.NetworkName, CIDRs: []string{}, Environments: []contentNetworkUse{}})
			n++
		}
		net := &out.Networks[n-1]
		if row.Cidr != "" && !slices.Contains(net.CIDRs, row.Cidr) {
			net.CIDRs = append(net.CIDRs, row.Cidr)
		}
		net.Environments = append(net.Environments, contentNetworkUse{
			Repository:      row.GithubOwner + "/" + row.GithubRepo,
			Branch:          strings.TrimPrefix(row.Ref, "refs/heads/"),
			Environment:     row.EnvironmentName,
			EnvironmentPath: row.EnvironmentPath,
			Teams:           row.Teams,
			CIDR:            row.Cidr,
		})
	}
	return out
}
