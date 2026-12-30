import { useState } from 'react'
import { AlertTriangle, CheckCircle2, Info, Network, Plus, ScanSearch, X, XCircle } from 'lucide-react'
import { api, ApiError } from '../../api/client'
import { useContentNetworks } from '../../api/hooks'
import type { BuilderConfigRequest, NetworkCheckFinding, NetworkCheckReport } from '../../api/types'
import { Button, Field, Input, Select, Spinner } from '../../ui'
import { cidrProblem, emptyVLANRow, sameCIDR, type HostDraft, type VLANRowDraft } from './model'

// VLANNetworksCard edits an Incus builder's VLAN networks: the site networks
// environments on this builder may use, each with the site subnet and the
// existing host bridge (and VLAN) it's on. Bridge names change from
// event to event, so the parent field suggests the bridges the connected hosts
// have right now, the network field suggests the content networks the
// environments in the content repos use, and Check Bridges verifies the
// mapping on every host before it is saved.
export function VLANNetworksCard({
  rows,
  dns,
  hosts,
  onChange,
  buildRequest,
}: {
  rows: VLANRowDraft[]
  dns: string
  hosts: HostDraft[]
  onChange: (patch: { vlanRows?: VLANRowDraft[]; vlanDNS?: string }) => void
  buildRequest: () => BuilderConfigRequest
}) {
  const update = (i: number, patch: Partial<VLANRowDraft>) => onChange({ vlanRows: rows.map((r, j) => (j === i ? { ...r, ...patch } : r)) })
  const remove = (i: number) => onChange({ vlanRows: rows.filter((_, j) => j !== i) })
  const add = () => onChange({ vlanRows: [...rows, emptyVLANRow()] })

  // Bridges LaForge doesn't manage, from every connected vlan host.
  const bridges = new Map<string, Set<string>>()
  hosts.forEach((h, i) => {
    if (h.networkType !== 'vlan') return
    for (const n of h.connection?.discovery.networks ?? []) {
      if (n.type !== 'bridge' || n.name.startsWith('lf-') || (n.managed && n.config?.['ipv4.address'] && n.config['ipv4.address'] !== 'none')) continue
      const label = h.connection?.credential.server_name || `Host ${i + 1}`
      bridges.set(n.name, (bridges.get(n.name) ?? new Set()).add(label))
    }
  })
  const bridgeNames = [...bridges.keys()].sort()
  const vlanHosts = hosts.filter((h) => h.networkType === 'vlan').length

  // Content networks the environments in the content repos use.
  const { data: used } = useContentNetworks()
  const usedNetworks = used?.networks ?? []
  const usedByName = new Map(usedNetworks.map((n) => [n.name, n]))
  const mapped = new Set(rows.map((r) => r.network).filter(Boolean))
  // Environments (repo, branch, file) and the networks each uses, so the
  // operator can pull in one event's networks without the other repos'.
  const environments = new Map<string, { label: string; networks: { name: string; cidr: string }[] }>()
  for (const n of usedNetworks) {
    for (const e of n.environments) {
      const key = `${e.repository}@${e.branch}:${e.environment_path}`
      const env = environments.get(key) ?? { label: `${e.repository} · ${e.branch} · ${e.environment}`, networks: [] }
      env.networks.push({ name: n.name, cidr: e.cidr })
      environments.set(key, env)
    }
  }
  const [fromEnv, setFromEnv] = useState('')
  const envUnmapped = (environments.get(fromEnv)?.networks ?? []).filter((n) => !mapped.has(n.name))
  const addFromEnv = () =>
    onChange({
      vlanRows: [...rows.filter((r) => r.network || r.parent), ...envUnmapped.map((n) => ({ ...emptyVLANRow(), network: n.name, cidr: n.cidr }))],
    })
  // Picking a known network name fills its CIDR when the content agrees on one.
  const setNetwork = (i: number, network: string) => {
    const known = usedByName.get(network)
    const patch: Partial<VLANRowDraft> = { network }
    if (!rows[i].cidr && known?.cidrs.length === 1) patch.cidr = known.cidrs[0]
    update(i, patch)
  }

  const [teams, setTeams] = useState('1')
  const [checking, setChecking] = useState(false)
  const [report, setReport] = useState<NetworkCheckReport | null>(null)
  const [checkError, setCheckError] = useState<string | null>(null)
  async function check() {
    setChecking(true)
    setCheckError(null)
    try {
      setReport(
        await api.post<NetworkCheckReport>('/builder-config-vlan-check', {
          config: buildRequest(),
          teams: Math.max(1, parseInt(teams, 10) || 1),
        }),
      )
    } catch (e) {
      setReport(null)
      setCheckError(e instanceof ApiError ? e.message : 'Could not check the bridges')
    } finally {
      setChecking(false)
    }
  }

  return (
    <div className="card p-4">
      <div className="mb-1 flex items-center gap-2 text-sm font-semibold text-fg">
        <Network size={14} className="text-fg-muted" /> VLAN Networks
      </div>
      <p className="mb-3 text-xs text-fg-muted">
        These are the networks environments on this builder can use. Each is a site subnet on a bridge that already exists on the
        <span className="font-medium text-fg"> VLAN (existing bridges)</span> hosts; LaForge never creates or deletes it. An environment can only use a network listed
        here, and its network&apos;s CIDR must match the one here, or the build fails before anything deploys. Put <span className="font-mono">{'{team}'}</span> in the bridge name for one
        bridge per team (<span className="font-mono">br-t{'{team}'}-corp</span>), or use one VLAN-aware trunk bridge with a VLAN and a per-team step (team <i>t</i> gets
        VLAN + (t−1) × step). Guests get static addresses from the CIDR; the gateway defaults to its <span className="font-mono">.1</span>. This list is shared by
        every VLAN host.
      </p>

      <div className="overflow-x-auto">
        <table className="w-full text-sm">
          <thead>
            <tr className="text-left text-xs text-fg-muted">
              <th className="pb-1 pr-2 font-medium">Network</th>
              <th className="pb-1 pr-2 font-medium">CIDR</th>
              <th className="pb-1 pr-2 font-medium">Parent Bridge</th>
              <th className="pb-1 pr-2 font-medium">VLAN</th>
              <th className="pb-1 pr-2 font-medium">VLAN Step</th>
              <th className="pb-1 pr-2 font-medium">Gateway</th>
              <th className="pb-1 pr-2 font-medium">DNS Servers</th>
              <th className="pb-1 pr-2 font-medium">MTU</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {rows.map((r, i) => (
              <tr key={r.key} className="align-top">
                <td className="py-1 pr-2">
                  <Input
                    value={r.network}
                    onChange={(e) => setNetwork(i, e.target.value.trim())}
                    list="vlan-content-networks"
                    placeholder="corp"
                    className="font-mono"
                  />
                  {r.network && usedByName.has(r.network) && (
                    <div className="mt-1 text-xs text-fg-subtle">
                      in {usedByName.get(r.network)!.environments.length} environment{usedByName.get(r.network)!.environments.length === 1 ? '' : 's'}
                    </div>
                  )}
                  {r.network && usedNetworks.length > 0 && !usedByName.has(r.network) && (
                    <div className="mt-1 text-xs text-warning">No environment in the content repos uses this network.</div>
                  )}
                </td>
                <td className="py-1 pr-2">
                  <Input value={r.cidr} onChange={(e) => update(i, { cidr: e.target.value.trim() })} placeholder="10.0.1.0/24" className="w-36 font-mono" />
                  {r.cidr && cidrProblem(r.cidr) && <div className="mt-1 text-xs text-danger">{cidrProblem(r.cidr)}</div>}
                  {r.cidr && !cidrProblem(r.cidr) && <CIDRMatch cidr={r.cidr} envs={usedByName.get(r.network)?.environments ?? []} />}
                </td>
                <td className="py-1 pr-2">
                  <Input value={r.parent} onChange={(e) => update(i, { parent: e.target.value.trim() })} list="vlan-bridges" placeholder="br-trunk" className="font-mono" />
                  {r.parent && !r.parent.includes('{team}') && bridgeNames.length > 0 && !bridges.has(r.parent) && (
                    <div className="mt-1 text-xs text-warning">Not found on any connected host.</div>
                  )}
                </td>
                <td className="w-24 py-1 pr-2">
                  <Input type="number" value={r.vlan} onChange={(e) => update(i, { vlan: e.target.value })} placeholder="untagged" />
                </td>
                <td className="w-24 py-1 pr-2">
                  <Input type="number" value={r.vlanStep} onChange={(e) => update(i, { vlanStep: e.target.value })} placeholder="0" disabled={!r.vlan} />
                </td>
                <td className="py-1 pr-2">
                  <Input value={r.gateway} onChange={(e) => update(i, { gateway: e.target.value.trim() })} placeholder=".1 of the network" className="font-mono" />
                </td>
                <td className="py-1 pr-2">
                  <Input value={r.dns} onChange={(e) => update(i, { dns: e.target.value })} placeholder="default" className="font-mono" />
                </td>
                <td className="w-24 py-1 pr-2">
                  <Input type="number" value={r.mtu} onChange={(e) => update(i, { mtu: e.target.value })} placeholder="auto" />
                </td>
                <td className="py-1">
                  <Button variant="danger" size="icon" onClick={() => remove(i)} aria-label="Remove network" title="Remove">
                    <X size={14} />
                  </Button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <datalist id="vlan-content-networks">
        {usedNetworks.map((n) => (
          <option key={n.name} value={n.name}>
            {[n.cidrs.join(', '), n.environments.map((e) => e.environment).join(', ')].filter(Boolean).join(' — ')}
          </option>
        ))}
      </datalist>
      <datalist id="vlan-bridges">
        {bridgeNames.map((n) => (
          <option key={n} value={n}>
            {[...(bridges.get(n) ?? [])].join(', ')}
          </option>
        ))}
      </datalist>
      {rows.length === 0 && <p className="text-xs text-danger">Add at least one network mapping.</p>}
      <div className="mt-2 flex flex-wrap items-center gap-2">
        <Button variant="primary" size="sm" onClick={add}>
          <Plus size={14} /> Add Network
        </Button>
        {environments.size > 0 && (
          <>
            <Select value={fromEnv} onChange={(e) => setFromEnv(e.target.value)} className="max-w-sm" aria-label="Environment to add networks from">
              <option value="">Add networks from an environment…</option>
              {[...environments.entries()]
                .sort((a, b) => a[1].label.localeCompare(b[1].label))
                .map(([key, env]) => (
                  <option key={key} value={key}>
                    {env.label}
                  </option>
                ))}
            </Select>
            <Button variant="primary" size="sm" onClick={addFromEnv} disabled={envUnmapped.length === 0}>
              <Plus size={14} /> {fromEnv && envUnmapped.length === 0 ? 'All Mapped' : envUnmapped.length ? `Add ${envUnmapped.length} Networks` : 'Add Networks'}
            </Button>
          </>
        )}
      </div>
      {bridgeNames.length > 0 && (
        <div className="mt-2 flex flex-wrap items-center gap-1 text-xs text-fg-subtle">
          Bridges on the hosts:
          {bridgeNames.map((n) => (
            <span key={n} className="rounded bg-surface-sunken px-1.5 py-0.5 font-mono text-fg" title={[...(bridges.get(n) ?? [])].join(', ')}>
              {n}
              {(bridges.get(n)?.size ?? 0) < vlanHosts && <span className="text-warning"> ({bridges.get(n)?.size}/{vlanHosts} hosts)</span>}
            </span>
          ))}
        </div>
      )}

      <Field label="Default DNS Servers" hint="Written into every guest's network config unless a network sets its own. Comma separated." className="mb-0 mt-4 max-w-md">
        <Input value={dns} onChange={(e) => onChange({ vlanDNS: e.target.value })} placeholder="10.200.0.53, 1.1.1.1" className="font-mono" />
      </Field>

      <div className="mt-4 border-t border-border pt-4">
        <div className="flex flex-wrap items-end gap-3">
          <Field label="Teams" hint="Check the mapping for this many teams." className="mb-0 w-32">
            <Input type="number" min={1} value={teams} onChange={(e) => setTeams(e.target.value)} />
          </Field>
          <Button variant="primary" onClick={check} disabled={checking || rows.length === 0}>
            {checking ? <Spinner /> : <ScanSearch size={14} />} Check Bridges
          </Button>
        </div>
        <p className="mt-2 text-xs text-fg-muted">
          Checks every VLAN host that serves a team: each bridge exists and isn&apos;t a NAT network, VLAN filtering is on where guests are tagged, and no two teams or
          networks share a bridge and VLAN on the same host. Each host is its own LAN, so teams on different hosts can use the same bridge names.
        </p>
        {checkError && <div className="mt-2 text-xs text-danger">{checkError}</div>}
        {report && <CheckReport report={report} />}
      </div>
    </div>
  )
}

// CIDRMatch says which environments declare a different CIDR for this network:
// a build of one of them fails until content and builder agree.
function CIDRMatch({ cidr, envs }: { cidr: string; envs: { environment: string; branch: string; cidr: string }[] }) {
  const off = envs.filter((e) => e.cidr && !sameCIDR(e.cidr, cidr))
  if (envs.length === 0 || off.length === 0) return null
  const label = off.map((e) => `${e.environment} (${e.branch}): ${e.cidr}`).join(', ')
  return (
    <div className="mt-1 max-w-xs text-xs text-warning" title={label}>
      {off.length === envs.length ? 'Environments use ' : `${off.length} of ${envs.length} environments use `}
      <span className="font-mono">{[...new Set(off.map((e) => e.cidr))].join(', ')}</span>; their builds will fail.
    </div>
  )
}

function CheckReport({ report }: { report: NetworkCheckReport }) {
  const errors = report.findings.filter((f) => f.severity === 'error').length
  const warnings = report.findings.filter((f) => f.severity === 'warning').length
  return (
    <div className="mt-3 flex flex-col gap-3">
      <div className={`flex items-center gap-2 text-sm font-medium ${errors ? 'text-danger' : warnings ? 'text-warning' : 'text-success'}`}>
        {errors ? <XCircle size={14} /> : warnings ? <AlertTriangle size={14} /> : <CheckCircle2 size={14} />}
        {errors ? `${errors} error${errors === 1 ? '' : 's'}` : 'No errors'}
        {warnings > 0 && `, ${warnings} warning${warnings === 1 ? '' : 's'}`}
      </div>
      {report.findings.length > 0 && (
        <ul className="flex flex-col gap-1 text-xs">
          {report.findings.map((f, i) => (
            <FindingRow key={i} f={f} />
          ))}
        </ul>
      )}
      {report.bridges.length > 0 && (
        <div className="overflow-x-auto">
          <table className="w-full text-xs">
            <thead>
              <tr className="text-left text-fg-muted">
                <th className="pb-1 pr-3 font-medium">Host</th>
                <th className="pb-1 pr-3 font-medium">Network</th>
                <th className="pb-1 pr-3 font-medium">Teams</th>
                <th className="pb-1 pr-3 font-medium">Bridge</th>
                <th className="pb-1 pr-3 font-medium">Guest VLAN</th>
                <th className="pb-1 pr-3 font-medium">Uplink VLAN</th>
                <th className="pb-1 pr-3 font-medium">Filtering</th>
                <th className="pb-1 pr-3 font-medium">MTU</th>
                <th className="pb-1 font-medium">State</th>
              </tr>
            </thead>
            <tbody>
              {report.bridges.map((b, i) => (
                <tr key={i} className="border-t border-border">
                  <td className="py-1 pr-3">{b.host}</td>
                  <td className="py-1 pr-3 font-mono">{b.network}</td>
                  <td className="py-1 pr-3">{b.teams.join(', ')}</td>
                  <td className="py-1 pr-3 font-mono">{b.bridge}</td>
                  <td className="py-1 pr-3">{b.vlan || 'untagged'}</td>
                  <td className="py-1 pr-3 font-mono">{b.uplink_vlan ? `${b.uplink_vlan} (${b.uplink_port})` : '—'}</td>
                  <td className="py-1 pr-3">{b.exists ? (b.vlan_filtering ? 'on' : 'off') : '—'}</td>
                  <td className="py-1 pr-3">{b.mtu || '—'}</td>
                  <td className={`py-1 ${!b.exists ? 'text-danger' : b.up ? 'text-success' : 'text-warning'}`}>{!b.exists ? 'Missing' : b.up ? 'Up' : 'Down'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

function FindingRow({ f }: { f: NetworkCheckFinding }) {
  const Icon = f.severity === 'error' ? XCircle : f.severity === 'warning' ? AlertTriangle : Info
  const tone = f.severity === 'error' ? 'text-danger' : f.severity === 'warning' ? 'text-warning' : 'text-fg-muted'
  return (
    <li className={`flex items-start gap-1.5 ${tone}`}>
      <Icon size={12} className="mt-0.5 shrink-0" />
      <span>
        {f.host && <span className="font-medium">{f.host}: </span>}
        {f.message}
      </span>
    </li>
  )
}
