package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/globalcptc/laforge/internal/agentpki"
	"github.com/globalcptc/laforge/internal/builder/incus"
	"github.com/globalcptc/laforge/internal/db"
)

// vlanBuilderConfig stores an Incus builder config whose one host is in vlan
// mode. Resolving it needs no live Incus server, so the API's access-control
// answer is the real builder's.
func vlanBuilderConfig(t *testing.T, env *apiTestEnv, name string) {
	t.Helper()
	ca, err := agentpki.GenerateCA("vlan-api-test")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key")
	if err := os.WriteFile(certPath, ca.CertPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, ca.KeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	hosts, _ := json.Marshal([]incus.HostConfig{{
		APIURL: "https://incus-a.invalid:8443", ClientCertPath: certPath, ClientKeyPath: keyPath,
		ServerCertPEM: string(ca.CertPEM), NetworkType: "vlan",
	}})
	if _, err := env.q.CreateBuilderConfig(context.Background(), db.CreateBuilderConfigParams{
		Name: name, Kind: "incus", IncusHosts: hosts, IncusImages: []byte("{}"), IncusSizes: []byte("{}"),
		IncusVlanNetworks: []byte(`{"networks":{"corp":{"cidr":"10.0.1.0/24","parent":"br-trunk","vlan":110,"vlan_step":100},"dmz":{"cidr":"10.0.2.0/24","parent":"br-t{team}-dmz"}}}`),
	}); err != nil {
		t.Fatalf("CreateBuilderConfig: %v", err)
	}
	// The test database is shared across tests: drop the config and what points at it.
	t.Cleanup(func() {
		ctx := context.Background()
		env.server.Pool.Exec(ctx, "UPDATE build SET configured_build_id = NULL WHERE configured_build_id IN (SELECT id FROM configured_build WHERE builder_config_name = $1)", name)
		env.server.Pool.Exec(ctx, "DELETE FROM configured_build WHERE builder_config_name = $1", name)
		env.server.Pool.Exec(ctx, "DELETE FROM builder_config WHERE name = $1", name)
	})
}

// TestVLANBuildRefusesAccessClose: on a build whose builder can't firewall its
// guests (Incus vlan mode), the API refuses close and reduce with 409 and a
// machine-readable code, queues no access task for them, still allows open,
// and tells the Build Access page why through access_control.
func TestVLANBuildRefusesAccessClose(t *testing.T) {
	env := setupAPITest(t)
	ctx := context.Background()
	build := realBuildFixture(t, env)
	vlanBuilderConfig(t, env, "vlan-site")
	cb, err := env.q.CreateConfiguredBuild(ctx, db.CreateConfiguredBuildParams{
		RepositoryID: env.repo.ID, Branch: "main", EnvironmentPath: "m7-two-team.yaml", BuilderConfigName: "vlan-site",
	})
	if err != nil {
		t.Fatalf("CreateConfiguredBuild: %v", err)
	}
	if _, err := env.server.Pool.Exec(ctx, "UPDATE build SET configured_build_id=$1 WHERE id=$2", cb.ID, build.ID); err != nil {
		t.Fatal(err)
	}
	grantAdmin(t, env, "the-owner")
	owner := signedInClient(t, env, "the-owner")
	accessURL := env.httpURL + "/builds/" + build.ID.String() + "/teams/1/access"

	post := func(body string) (int, map[string]any) {
		t.Helper()
		resp, err := owner.Do(mustRequest(t, http.MethodPost, accessURL, body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	accessTasks := func(kind string) int {
		t.Helper()
		var n int
		if err := env.server.Pool.QueryRow(ctx, "SELECT count(*) FROM task WHERE build_id=$1 AND kind=$2", build.ID, kind).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	for _, body := range []string{`{"action":"close"}`, `{"action":"reduce","reduce_minutes":15}`} {
		code, out := post(body)
		if code != http.StatusConflict {
			t.Fatalf("%s: status = %d, want 409 (%v)", body, code, out)
		}
		if out["code"] != "access_control_unsupported" {
			t.Fatalf("%s: code = %v, want access_control_unsupported", body, out["code"])
		}
		if msg, _ := out["error"].(string); !strings.Contains(msg, "VLAN") {
			t.Fatalf("%s: error = %q, want the builder's reason", body, msg)
		}
	}
	if n := accessTasks("close_access"); n != 0 {
		t.Fatalf("close_access tasks after refused close = %d, want 0", n)
	}
	team, err := env.q.GetTeamByNumber(ctx, db.GetTeamByNumberParams{BuildID: build.ID, TeamNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	if team.AccessOverrideState == "closed" {
		t.Fatalf("refused close recorded a closed override")
	}

	// Open is still allowed: it only attaches the NIC the builder already gave.
	if code, out := post(`{"action":"open"}`); code != http.StatusAccepted {
		t.Fatalf("open: status = %d, want 202 (%v)", code, out)
	}
	if n := accessTasks("open_access"); n != 1 {
		t.Fatalf("open_access tasks = %d, want 1", n)
	}

	resp, err := owner.Get(env.httpURL + "/builds/" + build.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var detail struct {
		AccessControl *accessControlView `json:"access_control"`
		Teams         []struct {
			TeamNumber    int32              `json:"team_number"`
			AccessControl *accessControlView `json:"access_control"`
		} `json:"teams"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&detail); err != nil {
		t.Fatal(err)
	}
	if detail.AccessControl == nil || detail.AccessControl.Supported || !strings.Contains(detail.AccessControl.Reason, "VLAN") {
		t.Fatalf("build access_control = %+v, want unsupported with the reason", detail.AccessControl)
	}
	if len(detail.Teams) == 0 {
		t.Fatal("build detail has no teams")
	}
	for _, tm := range detail.Teams {
		if tm.AccessControl == nil {
			t.Fatalf("team %d has no access_control", tm.TeamNumber)
		}
	}
}

// TestContentNetworks: GET /content-networks lists the content networks the
// environments in the content repos use, from the newest ingested revision of
// each repository branch (an older revision's networks are gone), grouped by
// name with their CIDRs and environments. No builder is involved, so a new
// builder gets the same suggestions. Instance admins only.
func TestContentNetworks(t *testing.T) {
	env := setupAPITest(t)
	emptyInstanceAdmins(t, env)
	ctx := context.Background()
	if err := env.server.SeedInstanceAdmins(ctx, []string{"exchanged-im-root"}); err != nil {
		t.Fatal(err)
	}

	// The test database is shared, so names here are unique to this test.
	revision := func(sha, ref string, networks map[string]string) db.ContentRevision {
		t.Helper()
		rev, err := env.q.CreateContentRevision(ctx, db.CreateContentRevisionParams{RepositoryID: env.repo.ID, CommitSha: sha, Ref: &ref})
		if err != nil {
			t.Fatal(err)
		}
		for name, cidr := range networks {
			if _, err := env.server.Pool.Exec(ctx, "INSERT INTO network (content_revision_id, path, name, cidr) VALUES ($1,$2,$3,$4)", rev.ID, "networks/"+name+".yaml", name, cidr); err != nil {
				t.Fatal(err)
			}
		}
		return rev
	}
	environment := func(rev db.ContentRevision, path, name string, teams int, placements map[string]string) {
		t.Helper()
		var envID string
		if err := env.server.Pool.QueryRow(ctx,
			"INSERT INTO environment (content_revision_id, path, name, teams) VALUES ($1,$2,$3,$4) RETURNING id::text",
			rev.ID, path, name, teams).Scan(&envID); err != nil {
			t.Fatal(err)
		}
		octet := 10
		for host, network := range placements {
			if _, err := env.server.Pool.Exec(ctx,
				"INSERT INTO placement (environment_id, network_name, object_kind, object_name, as_name, last_octet) VALUES ($1,$2,'host',$3,$3,$4)",
				envID, network, host, octet); err != nil {
				t.Fatal(err)
			}
			octet++
		}
	}

	// An older revision on the regional branch uses a network the newer one dropped.
	old := revision("cn-old", "refs/heads/cn-regional", map[string]string{"cn-legacy": "10.9.0.0/24"})
	environment(old, "regional.yaml", "regional", 12, map[string]string{"dc01": "cn-legacy"})
	if _, err := env.server.Pool.Exec(ctx, "UPDATE content_revision SET created_at = now() - interval '1 day' WHERE id = $1", old.ID); err != nil {
		t.Fatal(err)
	}
	regional := revision("cn-new", "refs/heads/cn-regional", map[string]string{"cn-corp": "10.0.1.0/24", "cn-dmz": "10.0.2.0/24"})
	environment(regional, "regional.yaml", "regional", 12, map[string]string{"dc01": "cn-corp", "fs01": "cn-corp", "web": "cn-dmz"})
	practice := revision("cn-practice", "refs/heads/cn-practice", map[string]string{"cn-corp": "10.50.1.0/24"})
	environment(practice, "practice.yaml", "practice", 3, map[string]string{"dc01": "cn-corp"})

	get := func(client *http.Client) (int, map[string]contentNetwork) {
		t.Helper()
		resp, err := client.Get(env.httpURL + "/content-networks")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out contentNetworksResponse
		json.NewDecoder(resp.Body).Decode(&out)
		byName := map[string]contentNetwork{}
		for _, n := range out.Networks {
			byName[n.Name] = n
		}
		return resp.StatusCode, byName
	}

	code, got := get(signedInClient(t, env, "im-root"))
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if _, ok := got["cn-legacy"]; ok {
		t.Fatal("cn-legacy listed: only the newest revision of a branch counts")
	}
	corp, ok := got["cn-corp"]
	if !ok || len(corp.Environments) != 2 {
		t.Fatalf("cn-corp = %+v, want two environments (each once, despite two hosts)", corp)
	}
	if len(corp.CIDRs) != 2 {
		t.Fatalf("cn-corp CIDRs = %v, want both branches' CIDRs", corp.CIDRs)
	}
	branches := map[string]bool{}
	for _, e := range corp.Environments {
		branches[e.Branch] = true
		if want := map[string]string{"cn-regional": "10.0.1.0/24", "cn-practice": "10.50.1.0/24"}[e.Branch]; e.CIDR != want {
			t.Fatalf("cn-corp in %s: cidr = %q, want %q (each environment's own)", e.Branch, e.CIDR, want)
		}
	}
	if !branches["cn-regional"] || !branches["cn-practice"] {
		t.Fatalf("cn-corp branches = %v, want cn-regional and cn-practice (refs/heads/ stripped)", branches)
	}
	if dmz := got["cn-dmz"]; len(dmz.Environments) != 1 || dmz.Environments[0].Environment != "regional" || dmz.Environments[0].Teams != 12 {
		t.Fatalf("cn-dmz = %+v, want the regional environment only", dmz)
	}

	grantAdmin(t, env, "repo-admin")
	if code, _ := get(signedInClient(t, env, "repo-admin")); code != http.StatusForbidden {
		t.Fatalf("non-instance-admin: status = %d, want 403", code)
	}
}
