// Mirrors of the real Go JSON shapes (internal/db/models.go and the
// handler-specific response types in internal/api). Kept as a plain
// hand-written file rather than codegen -- the backend has no OpenAPI/
// protobuf schema yet (the plan's long-term answer is Connect-RPC, not
// built yet), so this is the
// one place drift between Go and TS could happen; kept deliberately
// small and close to the wire shape to make that easy to spot.

// PublicConfig mirrors internal/api/config.go's own publicConfig --
// unauthenticated, safe to fetch before there's a session, since it's
// only ever used to build "Install on GitHub" links.
export interface PublicConfig {
  github_app_slug: string
}

export interface Repository {
  id: string
  github_owner: string
  github_repo: string
  created_at: string
}

export interface UnapprovedInstalledRepository {
  id: string
  installation_id: string
  github_owner: string
  github_repo: string
  github_repo_id: number
  created_at: string
  account_login: string
  account_type: string
}

// InstalledRepo/Installation mirror internal/api/installations.go's own
// installedRepoView/installationView -- every installation this instance
// knows about, each with every repo it covers and that repo's real
// approved/pending state (GET /installations), not just the ones still
// pending.
export interface InstalledRepo {
  github_owner: string
  github_repo: string
  github_repo_id: number
  approved: boolean
  repository_id?: string // LaForge's id, once approved
}

export interface Installation {
  id: string
  installation_id: number
  account_login: string
  account_type: string // "Organization" | "User"
  suspended: boolean
  created_at: string
  updated_at: string
  repos: InstalledRepo[]
}

export interface ConfiguredBuild {
  id: string
  repository_id: string
  branch: string
  environment_path: string
  builder_config_name: string
  auto_deploy_enabled: boolean
  /** Hold hosts on step-only content changes (mark them) instead of recreating them; off by default. */
  hold_on_step_change: boolean
  competition_started: boolean
  current_content_revision_id: string | null
  created_at: string
  /** Whether the current user has starred this configured build (favorites sort to the top). */
  favorited?: boolean
}

export interface Build {
  id: string
  configured_build_id: string | null
  content_revision_id: string
  environment_name: string
  status: 'planned' | 'deploying' | 'building' | 'finished' | 'failed' | 'tearing_down' | 'torn_down' | 'purged' | 'discarded'
  created_at: string
  // Set when the orchestrator's last reconcile of this build failed for a
  // reason that isn't a content error -- most often a build/builder
  // incompatibility (the chosen builder has no image for an os the environment
  // uses). Null/absent when the last reconcile succeeded.
  reconcile_error?: string | null
  // Commit facts + auto/manual marker are populated by the builds listing
  // (GET /repos/{id}/builds); other endpoints returning a bare build omit them.
  commit_sha?: string
  commit_message?: string | null
  committed_at?: string | null
  auto_built?: boolean
  // The ref (branch) of the build's commit, from its content_revision -- survives
  // even if the configured build is gone. May be "refs/heads/<branch>" or null.
  branch?: string | null
  // Number of teams the build materialized; populated by the builds listing
  // (GET /repos/{id}/builds), absent on endpoints returning a bare build.
  team_count?: number
}

export interface Team {
  id: string
  build_id: string
  team_number: number
  access_state: 'open' | 'closed'
  access_override_until: string | null
  // A manual override the schedule reconciler honors: '' = follow the
  // environment's access: windows; 'open'/'closed' = hold that state until
  // access_override_until (then the schedule resumes).
  access_override_state: '' | 'open' | 'closed'
  // The team's queued, running or last-failed open/close (internal/api/
  // access_change.go). access_state only flips once the builder call finishes,
  // which can take minutes; this is what shows it's on its way. Absent when
  // nothing is in flight.
  access_change?: AccessChange
}

export interface AccessChange {
  direction: 'opening' | 'closing'
  state: 'queued' | 'running' | 'failed'
  since: string
  attempts?: number
  error?: string
}

export type ObjectKind = 'network' | 'host' | 'container'
export type ObjectStatus =
  | 'pending'
  | 'deploying'
  | 'running'
  | 'building'
  | 'finished'
  | 'deploy_failed'
  | 'build_failed'
  | 'invalid'
  | 'destroy_queued'
  | 'destroying'
  | 'destroy_failed'
  | 'destroyed'
export type AgentStatus = 'booting' | 'healthy' | 'late' | 'missing'

export interface AgentHealth {
  last_heartbeat_at?: string
  agent_status: AgentStatus
}

/** Live power state at the hoster (builder truth), independent of the agent. '' = not yet polled. */
export type PowerState = '' | 'running' | 'stopped' | 'other' | 'missing'

export interface DeployedObject {
  /** Static public NIC address assigned by MicroCloud; retained through rebuilds. */
  public_address: string
  id: string
  team_id: string
  /** The human team number (1..N); sent by the flat host list (GET /builds/{id}/objects). */
  team_number?: number
  kind: ObjectKind
  object_name: string
  as_name: string | null
  network_name: string | null
  fingerprint: string
  status: ObjectStatus
  external_ref: string | null
  last_error: string | null
  updated_at: string
  power_state?: PowerState
  power_state_checked_at?: string | null
  // Where the hoster placed it: the Incus pool server or cluster member its
  // instance (or network) lives on. '' until the power poll reports it.
  instance_location?: string
  agent?: AgentHealth
  // What this object's next steps are waiting on: its `depends_on` that
  // haven't finished yet, or -- once it has worked up to a step with a
  // `wait_for:` -- that gate's targets ("bff-dc-01 · domain-ready"). Null/empty
  // while it has steps it can run. Drives the "Dependency Blocked" state.
  blocked_on?: string[] | null
  /** Set when the build holds hosts on step-only changes and this host's steps changed in the content: restart it from a step to apply them. */
  steps_changed_at?: string | null
}

/** One authored step a restart runs again (POST /builds/{id}/restart-steps). */
export interface RestartStep {
  group: number
  label?: string
  commands: number
}

/** One instance of the host in a restart-from-step request: eligible or not, and what happened. */
export interface RestartHost {
  id: string
  object_name: string
  as_name: string
  team_number: number
  status: ObjectStatus
  eligible: boolean
  running: boolean
  content_changed: boolean
  steps: RestartStep[]
  dependents: RebuildAffected[]
  /** This host's own wait_for targets that are themselves failed (e.g. "vdi-kali · vdi-ssh-ready"); restarting this host alone can't finish until they're restarted too. */
  failed_gate_targets?: string[]
  restarted: boolean
  skipped?: string
}

export interface RestartStepsResponse {
  hosts: RestartHost[]
  restarted: number
  dry_run: boolean
  from_group: number
}

// A builder's refusal to open/close access (Incus on existing VLAN bridges).
export interface AccessControl {
  supported: boolean
  reason?: string
}

export interface TeamSummary extends Team {
  objects: DeployedObject[]
  /** Set only when this team's builder can't control access. */
  access_control?: AccessControl
}

export interface AccessWindow {
  open: string
  close: string
}

export interface BuildDetail extends Build {
  teams: TeamSummary[]
  access?: AccessWindow[]
  /** Set when any team's builder can't control access: the Access page's banner. */
  access_control?: AccessControl
  // Commit + builder for the build header (resolved best-effort server-side).
  builder_config_name?: string
  builder_kind?: string
  // Branch the configured build tracks; empty for an ad-hoc build.
  branch?: string
}

export interface LFEvent {
  id: string
  build_id: string
  task_id: string | null
  deployed_object_id?: string | null
  kind: string
  message: string
  payload: unknown
  created_at: string
  /** Resolved host this event is about (as-name or content name); empty for build-level events. */
  host?: string
  team_number?: number | null
}

export interface Task {
  id: string
  build_id: string
  deployed_object_id: string | null
  kind: string
  payload: unknown
  status: 'pending' | 'leased' | 'done' | 'failed'
  attempts: number
  lease_owner: string | null
  lease_expires_at: string | null
  last_error: string | null
  created_at: string
  updated_at: string
}

export interface AgentTask {
  id: string
  deployed_object_id: string
  step_index: number
  command: string
  payload: unknown
  status: 'pending' | 'leased' | 'done' | 'failed'
  lease_expires_at: string | null
  attempts: number
  output: string | null
  last_error: string | null
  created_at: string
  updated_at: string
}

export interface Me {
  github_login: string
  avatar_url?: string
  is_instance_admin: boolean
  /** IANA timezone the UI renders timestamps in; empty means follow the browser. */
  timezone: string
}

export type AccessLevel = 'read' | 'build' | 'manage' | 'admin'

/** A personal API key, for an AI agent reading builds through the MCP server. The key itself is never returned after creation. */
export interface ApiKey {
  id: string
  name: string
  /** The key's first characters, e.g. "lfk_ab12cd34". */
  prefix: string
  scope: 'read'
  /** Empty means every repository the owner can read. */
  repository_ids: string[]
  created_at: string
  expires_at: string
  last_used_at: string | null
  revoked_at: string | null
  status: 'active' | 'expired' | 'revoked'
  /** "key" for a pasted key; "app" for a connected app, a key an app got by OAuth sign-in. */
  kind: 'key' | 'app'
  /** Where a connected app lives (its redirect host), e.g. "chatgpt.com". */
  client_host?: string
  /** Set on the admin listing only. */
  owner_login?: string
  owner_avatar_url?: string
}

/** A pending OAuth sign-in, as the consent page shows it. */
export interface OAuthRequest {
  client_name: string
  redirect_host: string
  expires_in_days: number
}

/** One MCP tool call made with an API key (the mcp_audit table). */
export interface McpActivity {
  id: string
  tool: string
  args: Record<string, unknown> | null
  build_id: string | null
  status: 'ok' | 'denied' | 'error' | 'rate_limited'
  error: string
  duration_ms: number
  result_bytes: number
  remote_addr: string
  user_agent: string
  created_at: string
  key_id: string
  key_name: string
  key_prefix: string
  /** Set on the admin listing only. */
  owner_login?: string
}

/** One page of MCP calls, newest first; `next` is the cursor for older calls. */
export interface McpActivityPage {
  items: McpActivity[]
  total: number
  next?: string
}

/** One step of what an MCP call did: a query, a page read, a power request. */
export interface McpTraceStep {
  at_ms: number
  ms: number
  kind: 'sql' | 'api' | 'power' | 'access'
  name: string
  detail?: string
  rows?: number
  status?: number
  bytes?: number
  response?: string
  error?: string
}

/** The full record of one MCP call (mcp_audit.detail). */
export interface McpCallDetail {
  request: { tool: string; arguments?: unknown; arguments_bytes: number; arguments_truncated?: boolean; build_id?: string }
  key: { id: string; name: string; prefix: string; owner: string; expires_at: string; limited_to?: string[]; readable_repositories: number }
  client: { ip?: string; user_agent?: string; protocol_version?: string; session_id?: string; headers?: Record<string, string> }
  timing: { queue_ms: number; access_ms: number; run_ms: number; encode_ms: number; total_ms: number }
  trace: McpTraceStep[]
  trace_dropped?: number
  result: { bytes: number; lists?: Record<string, number>; clipped_fields?: number; preview?: string; preview_truncated?: boolean }
  outcome: { status: McpActivity['status']; error?: string; phase?: string }
  server: { host?: string }
}

/** One MCP call with its detail; calls recorded before details were kept have none. */
export interface McpActivityWithDetail extends McpActivity {
  owner_login: string
  detail: McpCallDetail | null
}

export interface CreatedApiKey {
  key: ApiKey
  /** The full key, shown once. */
  token: string
}

export interface AdHocTarget {
  ids?: string[]
  team?: number
  kind?: 'host' | 'container'
  search?: string
  network?: string
  // Operate by tag: an object matches only if it carries every one of these
  // tags (empty value = "has this key"). Unlike `ids`, a tag target is
  // re-resolved at fire time, so a scheduled task by tag picks up hosts added
  // after it was scheduled.
  tags?: Record<string, string>
}

export interface AdHocResult {
  matched: number
  objects?: DeployedObject[]
  created?: AgentTask[]
}

export interface FindingInstance {
  team_number?: number // absent for an environment-level finding
  object_kind: 'environment' | 'network' | 'host' | 'container'
  object_name: string
  as_name?: string
  source: string // "direct" or "script:<name>"
  severity: number
  difficulty: number
  description: string
}

// Build -> Topology (GET /builds/{id}/topology): the deployed copies grouped
// into a per-team tree of networks and their members, enriched with content
// facts (CIDR, OS/image, size, dependencies).
export interface TopologyMember {
  object_id: string
  kind: 'host' | 'container'
  object_name: string
  as_name?: string
  status: ObjectStatus
  power_state?: PowerState
  os?: string
  image?: string
  size?: string
  depends_on?: string[]
  tags?: Record<string, string>
}
export interface TopologyNetwork {
  object_id?: string
  name: string
  cidr?: string
  status?: ObjectStatus
  members: TopologyMember[]
}
export interface TopologyTeam {
  team_number: number
  networks: TopologyNetwork[]
}
export interface TopologyResponse {
  teams: TopologyTeam[]
}

// Build -> Artifacts (GET /builds/{id}/artifacts): storage by class with sizes.
export interface ArtifactClass {
  class: string
  count: number
  bytes: number
  purgeable?: boolean
  on_demand?: boolean
  description: string
}
export interface ArtifactsResponse {
  classes: ArtifactClass[]
  total_bytes: number
}

export interface Person {
  id: string
  people_source_name: string
  username: string
  attributes: Record<string, string>
}

export type TeamHealth = 'completed' | 'failed_infra' | 'failed_steps' | 'failed_checkin' | 'in_progress'

export interface TeamStateCounts {
  team_number: number
  by_status: Record<string, number>
  by_health: Record<TeamHealth, number>
}

export interface FailureGroup {
  message: string
  count: number
  objects: string[]
}

export interface ActivityBucket {
  at: string
  active: number
}

export interface DashboardData {
  provisioning_by_status: Record<string, number>
  by_team: TeamStateCounts[]
  failures_by_cause: FailureGroup[]
  agent_activity: ActivityBucket[]
  resource_usage: ResourceBucket[]
}

// Build-wide average of each host metric over one time bucket (across every
// heartbeat in it). cpu/mem/disk are percentages (0-100); net_rx/net_tx are
// bytes/sec (download / upload).
export interface ResourceBucket {
  at: string
  cpu: number
  mem: number
  disk: number
  net_rx: number
  net_tx: number
}

export interface UpcomingChange {
  team: number
  kind: ObjectKind
  object_name: string
  as_name?: string
  network_name?: string
  change: 'new' | 'changed' | 'removed'
}

export interface UpcomingChanges {
  pending: boolean
  changes: UpcomingChange[]
}

export interface StepValidator {
  kind: string
  passed: boolean
  message?: string
  /** false for a check marked `revalidate: false`: it ran with the build, but revalidations skip it. Absent means true. */
  revalidate?: boolean
}

export interface StepStatus {
  step_index: number
  command: string
  status: 'pending' | 'leased' | 'done' | 'failed' | 'ignored' | 'blocked'
  attempts: number
  last_error?: string
  output?: string
  /** Set on the first command of a step with `wait_for:` -- what it (and every step after it) waits on, e.g. "bff-dc-01 · domain-ready". */
  wait_for?: string[]
  /** The authored step's own `milestone:` name, which other hosts can wait on. */
  milestone?: string
  // Which authored step this expanded command belongs to, so the sub-commands
  // of one step (write_file + execute + validate) group under one heading.
  group_index: number
  group_label?: string
  /** Index of this step's rendered counterpart in the Render tab (RenderedStep.index), so a step can link to its rendered script. -1 when there's no rendered counterpart. */
  render_index?: number
  validators: StepValidator[]
  /** When the agent started/finished this step (null until it does) -- for showing how long a step took. */
  started_at?: string | null
  finished_at?: string | null
}

// Builder-specific placement facts (label/value, varies by builder) plus the
// host's current passwords, for finding/logging into a host by hand.
export interface ObjectInfra {
  placement: { label: string; value: string }[]
  password?: string
  credentials?: HostCredential[]
}

// HostCredential is one account LaForge set a password for on a host (a
// set_password / create_user step, or the automatic admin step). applied is
// false until the agent has run that step -- the password shown is then the
// one the host is about to get.
export interface HostCredential {
  username: string
  password: string
  applied: boolean
  source: 'step' | 'environment'
  admin: boolean
}

export interface RenderedStep {
  index: number
  action: string
  script_name?: string
  rendered?: string
  /** `rendered` split into plain/templated runs so the Render tab can colorize what a template replaced; concatenating the texts reproduces `rendered`. */
  segments?: { text: string; templated: boolean }[]
  raw: Record<string, unknown>
}

// CloudInitView is the first-boot configuration a host received before any
// authored step ran -- the cloud-init / cloudbase-init / EC2Launch user-data
// (and, on Incus/MicroCloud Windows, the config-drive meta-data) that installs
// the agent. Mirrors internal/api.cloudInitView.
export interface CloudInitView {
  os: string
  format: string // 'cloud-init' | 'cloudbase-init' | 'ec2launch'
  delivery: string
  user_data: string
  meta_data?: string
  note?: string
  /** First-boot temporary admin password set by the user-data, usable until the agent runs its real set_password step. */
  temp_password?: string
  temp_username?: string
}

// ScheduledTask mirrors db.ScheduledTask (internal/db/scheduled_task.sql.go)
// -- a content-authored `schedule:` entry or a UI-created ad-hoc one,
// both dispatched by internal/orchestrator.DispatchDueScheduledTasks
// through the same real CreateAgentTask path immediate ad-hoc dispatch
// uses. The when_expr grammar is internal/schedule.
export interface PowerResult {
  object_id: string
  name: string
  error?: string
}

// A bulk power action is started in the background (POST /builds/{id}/power
// answers at once): started is how many hosts it is acting on, failed how many
// matched hosts were skipped because they aren't deployed (listed in results
// with their error). Each host's outcome lands on its Events tab.
export interface PowerActionResponse {
  started: number
  results: PowerResult[]
  failed: number
}

// One object a rebuild will tear down and recreate -- the target host plus,
// when cascading, everything in its team that depends on it.
export interface RebuildAffected {
  id: string
  object_name: string
  as_name: string
  kind: string
  team_number: number
}

export interface RebuildResponse {
  affected: RebuildAffected[]
  count: number
  dry_run: boolean
}

// Agent trust-anchor expiry (GET /cert-status): the mTLS CA that signs every
// per-host agent cert, and the gateway's server cert. No key material, dates only.
export interface CertInfo {
  configured: boolean
  subject?: string
  not_after?: string
  days_remaining: number
  expiring_soon: boolean
  expired: boolean
  error?: string
}

export interface CertStatus {
  warn_threshold_days: number
  ca: CertInfo
  server: CertInfo
}

// One realized external endpoint (GET /builds/{id}/external-access): the public
// address:port to connect to for a host's `public:` port.
export interface ExternalAccessEntry {
  deployed_object_id: string
  team_number: number
  object_name: string
  as_name: string | null
  kind: string
  protocol: string
  internal_port: string
  external_port: string
  public_address: string
}

// ExternalAccessExportRow (GET /builds/{id}/external-access/export): one
// endpoint plus how to log in -- the host's current admin account and password
// (blank for containers). password_applied is false until the agent has run the
// set_password step the password came from.
export interface ExternalAccessExportRow {
  team: number
  host: string
  ip: string
  port: string
  protocol: string
  username: string
  password: string
  deployed_object_id: string
  object_name: string
  kind: string
  internal_port: string
  public_address: string
  password_applied: boolean
  password_source?: 'step' | 'environment'
}

// ObjectConfig (GET /builds/{id}/objects/{objectId}/config): one host/container's
// full authored config from the build's content revision -- what the host info
// panel shows beyond runtime state.
export interface ConfigFinding {
  severity: number
  difficulty: number
  description: string
}

export interface ObjectConfig {
  public_address: string
  /** The instance's assigned internal IP (resolved from content). */
  address?: string
  kind: string
  name: string
  os?: string
  image?: string
  size?: string
  disk?: number
  command?: string[]
  tcp_ports?: string[]
  udp_ports?: string[]
  env?: Record<string, string>
  vars?: Record<string, string>
  tags?: Record<string, string>
  depends_on?: string[]
  /** Step-level waits on other hosts (`wait_for:`), e.g. "bff-dc-01 · domain-ready". */
  waits_for?: string[]
  findings?: ConfigFinding[]
}

export interface SchedulePreview {
  valid: boolean
  error?: string
  fires_once: boolean
  anchor?: string
  occurrences: string[]
}

export interface ScheduledTask {
  id: string
  build_id: string
  source: 'content' | 'adhoc'
  deployed_object_id: string | null
  schedule_index: number | null
  target: AdHocTarget | null
  when_expr: string
  command: string
  payload: unknown
  anchor: string
  fires_once: boolean
  next_fire_at: string | null
  status: 'pending' | 'fired' | 'canceled'
  created_by: string | null
  created_at: string
  updated_at: string
  // Enriched by ListScheduledTasksWithContextByBuild: the host this task targets
  // and the team it belongs to, plus a rollup of the agent_task runs it spawned.
  host_object_name: string | null
  host_as_name: string | null
  host_kind: string | null
  team_number: number | null
  run_total: number
  run_failed: number
  run_open: number
  last_run_id: string | null
  last_run_status: string
  last_run_finished_at: string | null
}

// ScheduledTaskRun is one agent_task a scheduled task spawned (its console
// output + status), from ListRunsForScheduledTask.
export interface ScheduledTaskRun {
  id: string
  step_index: number
  command: string
  payload: unknown
  status: string
  output: string | null
  last_error: string | null
  started_at: string | null
  finished_at: string | null
  created_at: string
  updated_at: string
}

export interface AgentHeartbeat {
  id: string
  deployed_object_id: string
  cert_fingerprint: string
  remote_addr: string | null
  next_poll_ms: number | null
  created_at: string
  // Basic host metrics sampled by the agent on this check-in (null from an
  // older agent or a metric it couldn't read). cpu/mem/disk are percentages;
  // net_rx/tx are bytes per second since the previous heartbeat.
  cpu_pct: number | null
  mem_pct: number | null
  disk_pct: number | null
  net_rx_bps: number | null
  net_tx_bps: number | null
}

// IncusImageRef/IncusSizeSpec mirror internal/builder/incus.ImageRef/
// SizeSpec's own JSON shape exactly (their json tags, added specifically
// so a builder_config row's incus_images/incus_sizes JSONB round-trips
// with no separate wire-format struct needed on the Go side either).
export interface IncusImageRef {
  fingerprint?: string
  alias: string
  server?: string
  protocol?: string
  vm: boolean
  /** 'snapshot': instances are copies of instance/snapshot instead of an image. */
  source?: 'snapshot'
  instance?: string
  snapshot?: string
  /** The project the template lives in, when not the builder's own. */
  source_project?: string
}

export interface IncusSizeSpec {
  cpu: string
  memory: string
  // Cloud instance type / flavor (AWS EC2 type, OpenStack flavor) for the
  // non-Incus builders; ignored by Incus, which uses cpu/memory.
  type?: string
}

// IncusHostConfig mirrors internal/builder/incus.HostConfig's own JSON
// shape exactly -- one pool member, for kind="incus"'s own incus_hosts
// array (migration 00014). kind="microcloud" doesn't use this at all; it
// uses the single incus_api_url/... fields below directly, since a real
// MicroCloud cluster has exactly one endpoint no matter how many members
// it has (any one answers for the whole cluster).
export type IncusNetworkType = 'bridge' | 'ovn' | 'vlan'

// VLANNetwork mirrors internal/builder/incus.VLANNetwork: one content network
// mapped onto a pre-existing host bridge (and, on a trunk bridge, a VLAN tag).
export interface VLANNetwork {
  /** Site subnet on this VLAN; guests are addressed from it and the content network's CIDR must match. */
  cidr: string
  /** Host bridge; `{team}` is replaced with the team number. */
  parent: string
  /** Team 1's VLAN tag on the guest NIC; 0/absent = untagged. */
  vlan?: number
  /** Added per team: team t gets vlan + (t-1) * vlan_step. */
  vlan_step?: number
  /** Default gateway; absent = the network's .1. */
  gateway?: string
  dns_servers?: string[]
  mtu?: number
}

// VLANNetworks mirrors internal/builder/incus.VLANNetworks -- the builder
// config's incus_vlan_networks column, shared by every vlan host.
export interface VLANNetworks {
  dns_servers?: string[]
  /** Keyed by content network name. */
  networks?: Record<string, VLANNetwork>
}

// The Check Bridges report (internal/builder.NetworkCheckReport).
export interface NetworkCheckFinding {
  severity: 'error' | 'warning' | 'info'
  host?: string
  network?: string
  team?: number
  bridge?: string
  message: string
}

export interface NetworkBridgeState {
  host: string
  network: string
  teams: number[]
  bridge: string
  vlan?: number
  exists: boolean
  managed: boolean
  up: boolean
  mtu?: number
  vlan_filtering: boolean
  uplink_port?: string
  uplink_vlan?: number
}

export interface NetworkCheckReport {
  bridges: NetworkBridgeState[]
  findings: NetworkCheckFinding[]
}

// GET /content-networks: the content networks the environments in the content
// repos use (newest revision of each branch), for the VLAN Networks card.
export interface ContentNetworkUse {
  repository: string
  branch: string
  environment: string
  environment_path: string
  teams: number
  cidr: string
}

export interface ContentNetwork {
  name: string
  cidrs: string[]
  environments: ContentNetworkUse[]
}

export interface ContentNetworks {
  networks: ContentNetwork[]
}

export interface IncusHostConfig {
  network_type?: IncusNetworkType
  credential_id?: string
  api_url: string
  client_cert_path: string
  client_key_path: string
  server_cert_pem: string
  ovn_uplink_network?: string
  storage_pool?: string
  operation_timeout_seconds?: number
}

// BuilderConfig mirrors internal/db.BuilderConfig -- the
// "what about the MicroCloud builder" gap: the real, named registry
// configured_build.builder_config_name looks up at deploy time
// (internal/runner.Runner.ResolveBuilderFromDB). Split (2026-09-25) into
// two genuinely separate real infrastructure shapes: "microcloud" is one
// real cluster (Ceph + OVN + LXD, the single incus_* fields below), and
// "incus" is a POOL of independent, non-clustered hosts (incus_hosts,
// one entry per host, team-assigned round-robin -- see
// internal/builder/incuspool's own doc comment).
export interface InstanceAdmin {
  github_login: string
  /** Who added them; null when seeded from LAFORGE_ADMIN_LOGINS on first startup. */
  added_by: string | null
  created_at: string
  /** Only known once they have signed in. */
  avatar_url: string | null
}

export interface RegistryCredential {
  id: string
  registry_host: string
  username: string
  created_at: string
}

export interface BuilderImageBuild {
  id: string
  builder_config_id: string
  kind: string
  status: 'pending' | 'running' | 'succeeded' | 'failed'
  image_fingerprint: string
  error: string
  created_at: string
  started_at: string | null
  finished_at: string | null
}

export interface ImageBuildLogResponse {
  id: string
  status: 'pending' | 'running' | 'succeeded' | 'failed'
  image_fingerprint: string
  error: string
  done: boolean
  lines: { seq: number; line: string }[]
}

export interface MicrocloudPublicAccess {
  type: 'proxy' | 'nic'
  network?: string
  cidr?: string
  ranges?: string
  gateway?: string
  dns?: string[]
  mtu?: number
  routes?: { to: string; via: string }[]
}

/** AWS only: account infrastructure. Empty fields fall back to the runner's AWS_* env vars. */
export interface AwsConfig {
  region?: string
  ecs_cluster?: string
  execution_role_arn?: string
  log_group?: string
  agent_init_image?: string
  /** EC2 key pair associated with instances so a Windows box's admin password is retrievable via get-password-data. */
  key_name?: string
  /** AWS account id the credential belongs to, captured at connect. Display-only. */
  account?: string
}

export interface BuilderConfig {
  id: string
  name: string
  kind: 'fake' | 'incus' | 'microcloud' | 'aws' | 'openstack'
  container_base_server: string
  container_base_alias: string
  docker_base_fingerprint: string
  incus_api_url: string | null
  incus_client_cert_path: string | null
  incus_client_key_path: string | null
  incus_server_cert_pem: string | null
  incus_ovn_uplink_network: string | null
  incus_storage_pool: string | null
  /** MicroCloud only: the LXD project everything is created in; null/empty is `default`. */
  incus_project?: string | null
  incus_operation_timeout_seconds: number | null
  incus_images: Record<string, IncusImageRef>
  incus_sizes: Record<string, IncusSizeSpec>
  incus_hosts: IncusHostConfig[]
  incus_one_team_per_host?: boolean
  incus_credential_id: string | null
  aws_credential_id?: string | null
  microcloud_public_access?: MicrocloudPublicAccess | null
  /** MicroCloud only: the LXD cluster group every instance is created into ("default" = whole cluster). */
  microcloud_cluster_group?: string
  aws_config?: AwsConfig | null
  external_access_ip: string | null
  external_port_min: number | null
  external_port_max: number | null
  /** User-chosen display color ("" = none, else a "#rrggbb" hex), shown as a pill wherever the builder name appears. */
  color?: string
  /** Cap on how many of this builder's tasks deploy at once (below the global runner pool); 0 = unlimited. */
  max_concurrency?: number
  /** Incus pools: cap on concurrent instance deploys on each host, critical-path first; 0 = unlimited. */
  incus_host_max_concurrency?: number
  /** Incus vlan mode: content network -> existing bridge/VLAN mapping. */
  incus_vlan_networks?: VLANNetworks
  created_at: string
  updated_at: string
}

// BuilderConfigRequest is the create/update request body -- mirrors
// internal/api/builder_configs.go's own builderConfigRequest.
export interface BuilderConfigRequest {
  kind: 'fake' | 'incus' | 'microcloud' | 'aws' | 'openstack'
  incus_api_url?: string
  incus_client_cert_path?: string
  incus_client_key_path?: string
  incus_server_cert_pem?: string
  incus_ovn_uplink_network?: string
  incus_storage_pool?: string
  incus_project?: string
  incus_operation_timeout_seconds?: number
  incus_images?: Record<string, IncusImageRef>
  incus_sizes?: Record<string, IncusSizeSpec>
  incus_hosts?: IncusHostConfig[]
  incus_one_team_per_host?: boolean
  incus_vlan_networks?: VLANNetworks
  incus_credential_id?: string
  aws_credential_id?: string
  microcloud_public_access?: MicrocloudPublicAccess
  microcloud_cluster_group?: string
  aws_config?: AwsConfig
  external_access_ip?: string
  external_port_min?: number
  external_port_max?: number
  color?: string
  max_concurrency?: number
  incus_host_max_concurrency?: number
}

// StoragePoolInfo/NetworkInfo/ImageInfo mirror internal/builder/incus's
// own discover.go types exactly -- real, live answers from the server
// itself (POST /builder-configs/probe/discover), not typed-in strings.
export interface StoragePoolInfo {
  name: string
  driver: string
  status: string
}

export interface NetworkInfo {
  config?: Record<string, string>
  name: string
  type: string // "physical" | "bridge" | "ovn" | ...
  managed: boolean
  status: string
}

export interface ImageInfo {
  fingerprint: string
  aliases: string[]
  architecture: string
  type: string // "container" | "virtual-machine"
  properties: {
    os: string
    release: string
    description: string
    /** AMI creation date (ISO-8601), publisher, and availability state — AWS only; empty on the on-prem builders. */
    created?: string
    owner?: string
    state?: string
  }
}

export interface Discovery {
  native_bridge_supported?: boolean
  storage_pools: StoragePoolInfo[]
  /** Full details for a bounded number of networks (likely uplinks first). */
  networks: NetworkInfo[]
  /** Every network name -- read cheaply, for clusters with hundreds of networks. */
  network_names?: string[]
  /** What discovery couldn't read; what it could is still returned. */
  warnings?: string[]
  images: ImageInfo[]
  /** MicroCloud only: the projects the server lets LaForge see. */
  projects?: ProjectInfo[]
  /** Instance snapshots (in the builder's project) that can serve as templates. */
  snapshots?: SnapshotInfo[]
  /** AWS only: the account's regions, and the chosen region's instance types.
   *  (AMIs come back in `images`.) */
  regions?: string[]
  instance_types?: string[]
  /** AWS only: latest Ubuntu 22.04 LTS x86_64 AMI in the chosen region -- the
   *  one-click "Add compose-host" pre-fills it. Empty when unresolved. */
  recommended_compose_ami?: string
}

// SnapshotInfo is one snapshot of an instance that could be a template --
// mirrors internal/builder.SnapshotInfo.
export interface SnapshotInfo {
  instance: string
  snapshot: string
  type: 'container' | 'virtual-machine'
  status: string
  description: string
  os: string
  release: string
  created_at: string
}

// TokenCheck is what POST /builder-connections/check found probing a trust
// token's addresses from the API server, without redeeming the token --
// mirrors internal/api/builder_probe.go's tokenCheckView.
export interface TokenCheck {
  client_name: string
  fingerprint: string
  expires_at?: string
  type?: string
  addresses: { address: string; reachable: boolean; fingerprint_matches: boolean; error?: string; millis: number }[]
  /** The address Connect would enroll through; empty if none would work. */
  will_use: string
}

// ProjectInfo is one Incus/LXD project and which resources it keeps separate
// from `default` -- mirrors internal/builder.ProjectInfo.
export interface ProjectInfo {
  name: string
  description: string
  features_networks: boolean
  features_images: boolean
  features_profiles: boolean
  features_storage_volumes: boolean
  restricted: boolean
  /** False when only the name was read; the fields above are then unknown. */
  detailed?: boolean
}

// BuilderConnection mirrors internal/api/builder_probe.go's connectionView:
// an enrolled Incus/MicroCloud server (never its key material) plus what it
// really has right now.
export interface BuilderCredentialSummary {
  id: string
  api_url: string
  server_name: string
  server_fingerprint: string
  created_at: string
}

export interface BuilderConnection {
  credential: BuilderCredentialSummary
  discovery: Discovery
}


// BranchInfo/EnvironmentFileInfo mirror internal/api/repo_browse.go --
// real dropdown sources for a configured build's branch and environment
// file, instead of a blind text field.
export interface BranchInfo {
  name: string
}

export interface ListBranchesResponse {
  default_branch: string
  branches: BranchInfo[]
}

export interface EnvironmentFileInfo {
  path: string
  name: string
}

export interface ListEnvironmentFilesResponse {
  files: EnvironmentFileInfo[]
  has_errors: boolean
  yaml_files: string[] // every .yaml/.yml on the branch, for the file picker
}

// BuilderSummary mirrors GET /builders: what anyone configuring a build
// needs to pick a builder.
export interface BuilderSummary {
  name: string
  kind: string
  color?: string
}

// DriftResource mirrors internal/builder.Resource -- one thing
// Builder.Inspect found already existing at the hoster.
export interface DriftResource {
  external_ref: string
  kind: string
}

// DriftReport mirrors internal/api/drift.go's own driftReportResponse --
// a leftover, finally wired to a real
// caller: Builder.Inspect's live answer, diffed against this build's own
// deployed_object rows.
export interface DriftReport {
  orphaned: DriftResource[]
  missing: DeployedObject[]
  tracked: number
}

// RepoAccess mirrors internal/api/builds_ui.go's repoAccessView: one
// repository's people -- GitHub's collaborators on it plus anyone an admin
// has set a level for. A person's level starts from their GitHub role; an
// admin's setting (level) replaces it, and 'none' takes access away.
export type RepoLevel = AccessLevel | 'none'

export interface RepoAccessPerson {
  login: string
  avatar_url: string
  github_role: string // '' when not a collaborator on GitHub
  github_level: RepoLevel
  level: RepoLevel | '' // '' = follows GitHub
  effective: RepoLevel
}

export interface RepoAccess {
  repository: Repository
  people: RepoAccessPerson[]
  github_error?: string
}

export interface MyRepoAccess {
  level: RepoLevel
  can_manage_access: boolean
}

// HomeData mirrors internal/api/home.go's homeView: what is live right now
// across every repository this person can access.
export interface HomeCounts {
  hosts: number
  containers: number
  networks: number
  objects_failed: number
  agents_healthy: number
  agents_late: number
  agents_missing: number
  agents_booting: number
  tasks_outstanding: number
  tasks_failed: number
}

export interface HomeBuild {
  id: string
  environment_name: string
  status: string
  created_at: string
  commit_sha: string
  ref: string
  builder_config_name: string
  teams: number
  teams_open: number
  counts: HomeCounts
  access?: AccessWindow[]
}

export interface HomeData {
  active_builds: number
  totals: HomeCounts
  repositories: { id: string; github_owner: string; github_repo: string; builds: HomeBuild[] }[]
  builders: {
    name: string
    kind: string
    color?: string
    active_builds: number
    teams: number
    counts: HomeCounts
    // Build-gating capacity signals from the latest collected metrics, worst-first
    // (storage pools, node memory, AWS quotas). Empty when the builder has reported
    // none yet (OpenStack, or before its first collection).
    capacity?: HomeCapacity[]
  }[]
  attention: AttentionItem[]
}

// HomeCapacity mirrors internal/api.homeCapacity: one build-gating signal. For an
// AWS quota (max set) the UI shows used/max; for a percent-full series (disk,
// memory, swap) max is absent and it shows just the percent.
export interface HomeCapacity {
  key: string
  label: string
  node?: string
  pct: number
  value: number
  max?: number
  unit: string
}

export interface AttentionItem {
  repository_id: string
  repository: string
  build_id: string
  environment_name: string
  category: string
  reason: string
}

// Builder backend-health stats (GET /builder-configs/{name}/stats) -- see
// docs/plans/builder-monitoring.md. Series are time-series for charts; gauges
// are the latest usage-vs-limit for quota bars.
export interface MetricPoint {
  t: string
  v: number
}
export interface MetricSeries {
  key: string
  label: string
  node: string
  unit: string
  points: MetricPoint[]
}
export interface MetricGauge {
  key: string
  label: string
  node: string
  unit: string
  value: number
  max?: number
}
export interface BuilderStats {
  series: MetricSeries[]
  gauges: MetricGauge[]
  warnings?: string[]
}

// Builder usage summary (GET /builder-configs/{name}/usage).
export interface UsageBuild {
  id: string
  status: string
  environment_name: string
  created_at: string
}
export interface UsageResource {
  kind: string
  running: number
  total: number
}
export interface UsagePublic {
  public_address: string
  protocol: string
  external_port: string
  object_name: string
  as_name?: string | null
  team_number: number
  build_id: string
}
export interface BuilderUsage {
  active_builds: UsageBuild[]
  resources: UsageResource[]
  public: UsagePublic[]
}

// BuildReadiness is the pre-deploy quota check for a build's builder. checked is
// false when the builder has no quota check (every kind but AWS); warnings lists
// the account limits this build would exceed. See GET /builds/{id}/readiness.
export interface BuildReadiness {
  checked: boolean
  warnings: string[]
}

// Revalidation (POST /builds/{id}/revalidate): re-runs every validator on the
// chosen hosts and reports what each check says now. Changes nothing on the
// host except its status, finished <-> invalid.
export interface RevalidateHost {
  object_id: string
  name: string
  team_number: number
  run_id?: string
  reason?: string // why it was skipped
}

export interface RevalidateResponse {
  report_id?: string // empty when no host could be revalidated
  started: RevalidateHost[]
  skipped: RevalidateHost[]
}

export interface ValidationCheck {
  kind: string
  args: Record<string, unknown> | null
  passed: boolean | null // null: not run yet
  message?: string
}

export interface ValidationStep {
  step_index: number
  // pending/leased: not run yet; done; failed; ignored (failed on a step marked
  // ignore_errors -- shown, never fails the run)
  status: string
  ignore_errors: boolean
  error?: string
  checks: ValidationCheck[]
}

export type ValidationRunStatus = 'running' | 'passed' | 'failed' | 'canceled' | 'timed_out'

export interface ValidationRun {
  id: string
  report_id: string
  object_id: string
  name?: string
  kind?: string
  team_number?: number
  status: ValidationRunStatus
  status_before: string
  status_after?: string
  created_at: string
  finished_at?: string
  steps: ValidationStep[]
}

export interface ValidationReport {
  report_id: string
  created_at: string
  finished_at?: string
  hosts: number
  running: number
  passed: number
  failed: number
  incomplete: number
  runs?: ValidationRun[]
}
