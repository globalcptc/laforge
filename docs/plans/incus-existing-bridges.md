# Incus: VLAN Network Mode (Existing Bridges) — Design

Status: **implemented** (uncommitted). User docs: `docs/builders/incus.md#vlan-networks-existing-bridges`. The mode is `vlan`, and the column is `incus_vlan_networks`.

## Goal

At a physical-hardware event, managed switches carry one VLAN per team network.
The Incus hosts already have Linux bridges for those VLANs (either one bridge
per VLAN such as `br-vlan123`, or one VLAN-aware trunk bridge). LaForge must
attach each guest to the right bridge/VLAN and give it its content address. It
must never create, reconfigure or delete those bridges.

This is a third value of the Incus builder's per-host `network_type`, alongside
`bridge` (LaForge-created, host-routed, NATed) and `ovn`:

```
network_type: "vlan"
```

MicroCloud is untouched.

## 1. Where the bridge/VLAN mapping lives

**In the builder config only, not in content.** VLAN IDs and bridge names are
facts about one site's switches and hosts. Content stays portable: the same
environment deploys on OVN in the lab and on VLANs at the event, unchanged.

One new builder-level JSONB column, `incus_vlan_networks` (migration 00084).
It is builder-level rather than per host because VLANs are a switch-wide fact
and the bridges are usually named identically on every host. Each host still
opts in with its own `network_type: "vlan"`.

```json
{
  "dns_servers": ["10.200.0.53", "1.1.1.1"],
  "networks": {
    "corp": { "parent": "br-trunk", "vlan": 110, "vlan_step": 100 },
    "dmz":  { "parent": "br-trunk", "vlan": 120, "vlan_step": 100, "gateway": "10.0.2.254" },
    "vdi":  { "parent": "br-vdi-t{team}", "mtu": 9000, "dns_servers": ["10.0.9.10"] }
  }
}
```

Keys of `networks` are **content network names**. Per entry:

| Field | Meaning |
|---|---|
| `parent` | Host bridge name. `{team}` is replaced with the team number (`br-t{team}-corp` → `br-t3-corp`). Required. |
| `vlan` | Optional. Team 1's VLAN ID, set as `vlan=` on a `nictype: bridged` NIC (the parent must be a VLAN-aware bridge, `vlan_filtering 1`). Omit when the bridge itself is already on the VLAN. |
| `vlan_step` | Added per team: team *t* gets `vlan + (t-1) * vlan_step`. 0 means every team gets the same VLAN, which is refused unless `parent` contains `{team}` (see §5). |
| `gateway` | Default gateway IP. Defaults to the content CIDR's `.1`, LaForge's usual convention. |
| `dns_servers` | Overrides the top-level `dns_servers` for this network. |
| `mtu` | Optional MTU written into the guest network config. |

The two VLAN styles are both covered: per-VLAN bridges use `parent` (often with
`{team}`) and no `vlan`. A trunk bridge uses one `parent` plus `vlan`/`vlan_step`.

## 2. DeployNetwork / DestroyNetwork

`DeployNetwork` (vlan mode):
1. Looks up the content network (new `NetworkSpec.Name`) in the mapping. A missing
   entry is a `builder.ErrPermanentConfig` error naming the network.
2. Resolves `parent` and VLAN for `spec.Team`.
3. `GET /1.0/networks/<parent>` checks that the bridge exists on this host and has
   `type: bridge`. It refuses a LaForge-managed `lf-*` network, and a managed Incus
   bridge that has its own `ipv4.address`, because that would put a NAT/DHCP host
   on the VLAN. A missing bridge is a retryable error that names the host, since
   the operator may still be building it.
4. Returns the reference `vlan:<parent>[.<vlan>]`. **No create call is made.**

`DestroyNetwork`: a reference with the `vlan:` prefix is a no-op. It deletes
nothing, patches nothing and skips `teardownNetworkAccess`. This holds whatever
the current mode is, so a config that was later switched still never deletes a
host bridge. An `lf-*` reference still deletes as it does today.

## 3. Guest NIC and addressing

Guest NIC (host, compose host, VM or container):

```
eth0: { type: nic, nictype: bridged, parent: <parent>, vlan: "<id>"?, hwaddr: <deterministic> }
```

`ipv4.address` is not set: it only works with Incus-managed DHCP. `hwaddr` is
derived from the instance's external name (`00:16:3e:` + 3 hash bytes, the Incus
OUI), so the network config can match the NIC by MAC. Inside a VM the
interface is not called `eth0`.

**Addressing is static and set from LaForge's own data.** The host's content
address, the content CIDR's prefix length, the gateway, DNS and MTU are rendered
as cloud-init **network-config v1**. cloud-init and cloudbase-init (NoCloud) both
read v1:

```yaml
version: 1
config:
  - type: physical
    name: eth0
    mac_address: "00:16:3e:ab:cd:ef"
    mtu: 1500            # only if set
    subnets:
      - type: static
        address: 10.0.1.11/24
        gateway: 10.0.1.1
        dns_nameservers: [10.200.0.53]
```

Delivery follows the path the user-data already takes:
- Config-drive ISO path (Windows, or Linux with the agent embedded): a
  `network-config` file is added to the cidata ISO. In vlan mode a Windows
  host always gets the ISO, even with agent delivery off, because it needs its IP.
- Lxd-socket path (Linux without an embedded agent): the instance config key
  `cloud-init.network-config`.

This needs two new builder-neutral fields, `NetworkName` (content name) and
`NetworkCIDR`, on `HostSpec`/`ContainerSpec`, filled by the runner. Today only
the compact `t<team><net>` display hint reaches the builder. `NetworkSpec` gains
`Name` for the same reason.

**DHCP on the VLAN** is neither required nor used. A static config disables the
guest's DHCP client, so a site DHCP server is harmless as long as its pool does
not overlap the content addresses (documented).

**Native OCI `container:`** gets a static address from the LaForge agent. OCI
images have no cloud-init, and an unmanaged bridge has no Incus DHCP for the
NIC's `ipv4.address` to feed. The agent, however, is already the container's
entrypoint in supervisor mode (`LAFORGE_SUPERVISE`), and it starts the image's
real command as a child. In vlan mode the builder also sets these
environment variables on the container:

| Variable | Example |
|---|---|
| `LAFORGE_NET_IFACE` | `eth0` |
| `LAFORGE_NET_ADDRESS` | `10.0.1.20/24` |
| `LAFORGE_NET_GATEWAY` | `10.0.1.1` |
| `LAFORGE_NET_DNS` | `10.200.0.53,1.1.1.1` |
| `LAFORGE_NET_MTU` | `1500` (optional) |

`run_container` applies them **before** it starts the gateway loop or the
child. It brings the link up, flushes any address an image or DHCP client added,
adds the address, sets the MTU, replaces the default route and writes
`/etc/resolv.conf`. Root in the container has `CAP_NET_ADMIN` over its own
network namespace. The agent uses raw rtnetlink through `libc`, because OCI
images often have no `ip` binary and the agent stays dependency-light. If a
step fails, the agent logs it and retries a few times. If it still fails, it
starts the app anyway, because the supervisor rule is that the service always
comes up. The failure is visible as a missing check-in, since the gateway is
unreachable without the address.

Constraints:
- **Agent delivery is required.** With no agent binary (delivery off), a native
  container in vlan mode is refused with a permanent config error that says
  to turn agent delivery on or use a compose container. A container on the
  wrong IP is worse than a refusal.
- A container restart re-runs the entrypoint, so the address is re-applied, and
  the setup is idempotent.
- Hosts never set `LAFORGE_NET_*`, so `run_host` is unchanged. OVN and bridge mode
  never set it either, because Incus DHCP still addresses their containers.
- Linux only. The agent's network setup is `#[cfg(target_os = "linux")]`.

## 4. Features that assume LaForge-owned networks

| Feature | Vlan mode | Why |
|---|---|---|
| `visible_from`, private `ports:` (`ConfigureNetworkAccess`) | **No-op + logged warning**; enforcing it is the job of the upstream router/firewall | Incus ACLs only attach to Incus-*managed* networks. An unmanaged bridge's NICs can't carry `security.acls`, and inter-VLAN routing happens upstream anyway. A no-op keeps the reconciler from failing every build; the docs say plainly that LaForge enforces nothing here. |
| Access close / reduce / scheduled `access:` windows | **Refused**, with the failure surfaced properly in the API and UI (see §4a) | Reporting a team as closed while it isn't would be a dangerous lie. Detaching eth0 is ruled out. |
| Access open | No-op success | There is nothing to undo, and open must never wedge. |
| `public:` external access | **Refused** (the existing "requires native bridge networking" check, with a reworded message: publish ports via upstream NAT) | Incus NAT proxy devices need a managed network with a static `ipv4.address`. |
| Network rebuild | Works: Destroy is a no-op and Deploy re-validates. The guest cascade recreates the guests. | |
| Per-team isolation | **The switches' job** (one VLAN per team network). LaForge validates the mapping (§5). | Teams may share an Incus host. Unlike `bridge` mode, there is no host routing table involved, so one-team-per-host is **not** forced. |
| Inspect / stats | Unchanged. Existing bridges aren't `lf-*`, so they never show up as LaForge resources or orphans. | |

## 4a. Refusing access close end to end

Access control becomes a builder **capability**, so the refusal happens before
a task is queued and not only when a runner task fails.

- **Builder:** a new optional interface `builder.AccessControlReporter` with
  `AccessControl(team string) (supported bool, reason string)`. The Incus builder
  returns false in vlan mode, with the reason "this builder attaches guests to
  existing VLAN bridges; LaForge cannot firewall them. Close access on the
  upstream switch or firewall." `incuspool.Pool` asks the host that team maps to.
  Builders that don't implement the interface are treated as supported.
- **`CloseAccess`** in vlan mode returns `builder.ErrPermanentConfig` with that
  reason, as a backstop. The runner fails the task on the first attempt instead
  of retrying. `OpenAccess` stays a no-op success.
- **API, `POST /builds/{id}/teams/{team}/access`:** `close` and `reduce` answer
  **409 Conflict** with `{"error": <reason>, "code": "access_control_unsupported"}`
  and record no override and no task. `open` and `extend` still succeed (no-ops).
- **Build detail API:** each build gains `access_control: {supported: bool,
  reason?: string}`, resolved from its builder config. It is cached like the
  compatibility check.
- **Access reconciler (`orchestrator/access.go`):** when access control is
  unsupported, it never queues `close_access`. If the environment declares
  `access:` windows, it records **one** `access.unsupported` warning event per
  build and leaves the teams `open`, rather than piling up failing tasks every
  pass.
- **Compatibility check:** an environment with `access:` windows on a vlan
  builder gets a visible build warning (not a failure), so the operator learns
  about it before the first window closes.
- **UI, Build Access page:**
  - When `access_control.supported` is false, a **danger-toned banner** at the
    top, titled **Access Control Unavailable**, shows the reason and, when the
    environment has windows, adds that its schedule is not enforced.
  - **Close**, **Close All** and **Reduce** are disabled, with the reason as their
    tooltip. **Open** and **Extend** stay usable.
  - Each team's badge reads **Not Enforced** instead of Open or Closed.
  - If a 409 still arrives (stale page), the error toast shows the server's
    reason instead of a generic "close failed".

## 5. Validation (pre-build, permanent errors)

- `builderconfig.Resolve`: if any host is `vlan`, `incus_vlan_networks.networks`
  must be non-empty and every entry needs a `parent`, a VLAN in 1–4094 for each
  team it will be used for, valid IPs, and an MTU of 0 or between 576 and 9216.
- `Pool.ValidateTeamCount(n)`: for every mapping, teams 1..n must resolve to
  **distinct (parent, vlan)** segments, and no two content networks may resolve
  to the same segment for the same team. This catches "every team on one VLAN"
  before anything deploys.
- New optional hook `ValidateNetworks(names []string) error`, called from
  `checkBuilderCompatibility` like `ImageNames`: every content network in the
  environment must have a mapping, the same way an unmapped `os` already fails.

## 6. Config, API, wizard, UI

- Migration `00084_incus_vlan_networks.sql`: `ALTER TABLE builder_config ADD
  COLUMN incus_vlan_networks jsonb`. It also extends the `laforge_mcp` column
  grant. sqlc is regenerated.
- `incus.HostConfig.NetworkType` accepts `vlan`. `incus.Config` gains
  `VLANNetworks`.
- API `builder_configs.go`: read/write `incus_vlan_networks`.
- Wizard Placement step: the per-host Network Type select gets **VLAN (Existing
  Bridges)**. When any host uses it, a **VLAN Networks** card appears with a
  table: Network, Parent Bridge, VLAN, VLAN Step, Gateway, DNS Servers, MTU, plus
  top-level DNS Servers. Coloured add/remove buttons. Review shows the mapping.
  An optional bridge picker from the host's `/1.0/networks` (unmanaged bridges)
  could use the same discovery that already lists uplinks.
- Docs: `docs/builders/incus.md` gets a "VLAN Networks (Existing Bridges)" section with the
  host/switch prerequisites, the feature table above and examples.
  `CONFIGURATION.md` documents the column and JSON shape.

- Agent: `agent/src/netsetup.rs` (rtnetlink address, route and MTU, plus
  `resolv.conf`), called from `run_container` and covered by unit tests for the
  env parsing and message building. Cross-compiled per the usual agent
  build (rustup's rustc, musl target).

## Decided

- Mode name: **`vlan`**. The column is `incus_vlan_networks`.
- Native OCI containers: **static address set by the agent** (§3). They need
  agent delivery.
- Access close: **refused**, with a capability flag, a 409 from the API and a
  disabled, explained UI (§4a).
- `visible_from` / private `ports:`: **logged, nothing enforced**. One
  `network_access.not_enforced` event per build, plus the docs.
- Bridge mapping: **one builder-level mapping shared by every vlan host**.
- Gateway: **configurable per network, defaulting to the CIDR's `.1`**.
- Agent network setup failure: **the container fails** (§3a).
- Wizard: bridge names change every event, so the mapping is **edited per event
  in the wizard, with a picker fed by the hosts' live bridges and a check that
  every mapped bridge exists on every vlan host** (§6a).
- The builder's VLAN networks are **the networks environments may use**. Each
  has a **required `cidr`** (the site subnet, the same for every team): guests
  are addressed from it, and the content network of the same name must declare
  the same CIDR (`SiteNetworkChecker.ValidateNetworks`, pre-build; and again in
  `resolve` at deploy). A `{team}`-templated CIDR isn't supported: content
  CIDRs are fixed per network, so it could never match. Content-repo network
  suggestions stay as a helper for filling in the list.

## 3a. When the agent cannot set a container's address

The agent does **not** start the app. It retries the setup for about 30 seconds,
then writes one line to the container console (`laforge-agent: network setup
failed: <step>: <errno>`) and exits non-zero, which stops the container. This is
the one deliberate exception to silent-by-default logging. The console is
visible only to the operator through Incus, and the line carries no identity.

`DeployContainer` (vlan mode, agent present) then waits for the container to
settle. After start it polls the instance state for up to 45 seconds:
- **Stopped:** it reads the console log
  (`/1.0/instances/<n>/console`), and the deploy fails with
  "container network setup failed on <parent> VLAN <id>: <agent line>". The
  object shows Deploy Failed with that message in its event timeline, and a
  retry is a normal rebuild.
- **Still running after the window:** setup succeeded and the deploy completes.
  A later restart re-runs the setup. If it fails then, the container stops, and
  that shows up through the normal agent-lost handling.

The never-checked-in watchdog remains the backstop for anything slower.

## 6a. Wizard: bridges change every event

Bridge names and VLAN IDs differ per event, so the mapping is a normal,
editable part of the builder config, changed in the wizard before each event,
not something baked into content or code.

- **VLAN Networks card** (Placement step, shown when any host is `vlan`): one row
  per content network: Network, Parent Bridge, VLAN, VLAN Step, Gateway
  (placeholder ".1 of the network"), DNS Servers, MTU.
- **Parent Bridge** is a combobox. It suggests the bridges the connected hosts
  actually have now, from the existing network discovery (`ListNetworks`,
  filtered to bridges that LaForge doesn't manage), so the new event's names
  can be picked rather than typed. Free text is still allowed for `{team}`
  templates and for hosts not yet connected.
- **Network** suggests the names the environments in the content repos use, so
  a typo is caught here rather than at build time. Network names come from the
  content, not from a builder, so a new builder gets them too. `GET
  /content-networks` (instance admins) lists them from the newest ingested
  revision of each repository branch (placement rows), grouped by name with
  CIDRs and environments. An environment picker adds that environment's
  unmapped networks as rows.
- **Check Bridges** button (accent blue): for every vlan host and every team
  count up to the environment's, it resolves each row's parent and VLAN and
  reports, per host, any bridge that is missing or is a managed network with
  its own address. It also reports any two teams or networks that land on the
  same segment. It reuses the same resolution code as `DeployNetwork` and
  `ValidateTeamCount` through a new `POST /builder-configs/{name}/vlan-check`.
- **Review step** shows the resolved table for team 1 and team N, so the operator
  sees exactly which VLAN each team gets before saving.

## 6b. Cross-host bridge consistency

A team lives on exactly one host (`hostForTeam`: team *t* goes to host
`(t-1) % N`). Every host still has to wire the same mapping row to the same
switch segment, or team 3 lands on a different VLAN from team 1 with nothing
visibly wrong. LaForge can't see switch port config, but Incus's
`GET /1.0/networks/<name>/state` reports, for any host interface (managed or
not):
- `bridge.vlan_filtering`, `bridge.vlan_default` and `bridge.upper_devices`
  (the bridge's ports);
- for a VLAN sub-interface port (`eno1.123`), `vlan.lower_device` and `vlan.vid`;
- `mtu` and `state` (up/down).

From these the check computes a **bridge fingerprint** per host and row:
exists, unmanaged, link up, MTU, VLAN filtering, and the **uplink VLAN** (the
VID of the bridge's VLAN sub-interface port, if it has one). It then compares
them:

| Check | Applies to | Result |
|---|---|---|
| The bridge is missing on a host that serves a team using it | all rows | **error** |
| The bridge is LaForge-managed (`lf-*`) or managed with its own `ipv4.address` | all rows | **error** |
| The row sets `vlan`, but the bridge has `vlan_filtering` off on some host | trunk style | **error** (Incus would refuse the NIC, or tagging would do nothing) |
| The uplink VLAN differs between hosts for a non-templated bridge (`br-corp` is `eno1.110` on host 1 but `eno1.111` on host 2) | per-VLAN bridges | **error** |
| The uplink VLAN of a `{team}`-templated bridge repeats across teams | per-team bridges | **error** (two teams on one segment) |
| MTU differs between hosts, or from the row's `mtu` | all rows | **warning** |
| Link down | all rows | **warning** |
| The uplink VLAN can't be determined (the port is a bond or plain NIC, i.e. an access port on the switch) | per-VLAN bridges | **info**: "VLAN is set by the switch port; LaForge cannot verify it" |

Teams are checked per serving host. A `{team}`-templated bridge such as
`br-t3-corp` only has to exist on the host that serves team 3, not on every
host. Rows without a template must exist on every host that serves any team.

Where this runs:
- **Check Bridges** (wizard, §6a): the full report as a per-host by per-row grid,
  with the fingerprint values shown, so you can see host 2's odd VLAN at a
  glance.
- **Pre-build compatibility check:** the same function, cached for an hour like
  the image check. Errors fail the build before anything deploys, and warnings
  appear on the build.
- **`DeployNetwork`:** the single-host subset (exists, unmanaged, VLAN filtering
  when `vlan` is set), as a last guard.
