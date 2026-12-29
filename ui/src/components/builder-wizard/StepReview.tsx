import { Badge } from '../../ui'
import { KIND_LABEL, isCloud, resolveVLANRow, shortFingerprint, usesVLAN, type Draft } from './model'

export function StepReview({ draft }: { draft: Draft }) {
  const cloud = isCloud(draft.kind)
  return (
    <div className="flex flex-col gap-4 text-sm">
      <Section title="Builder">
        <Row label="Name">
          <span className="font-mono">{draft.name}</span>
        </Row>
        <Row label="Type">{KIND_LABEL[draft.kind]}</Row>
      </Section>

      {cloud && (
        <>
          <Section title="Account">
            {draft.kind === 'aws' ? (
              <>
                <Row label="Credential">
                  {draft.awsCredentialId ? (
                    <span>IAM access key{draft.awsConfig?.account ? ` · account ${draft.awsConfig.account}` : ''}</span>
                  ) : (
                    'runner instance role'
                  )}
                </Row>
                <Row label="Region">
                  <span className="font-mono">{draft.awsConfig?.region || '—'}</span>
                </Row>
                {draft.awsConfig?.execution_role_arn && (
                  <Row label="Execution role">
                    <span className="font-mono">{draft.awsConfig.execution_role_arn}</span>
                  </Row>
                )}
              </>
            ) : (
              <Row label="Source">Runner environment (OS_* / OS_REGION_NAME)</Row>
            )}
          </Section>
          <Section title="Images">
            {draft.images.filter((i) => i.name && i.fingerprint).length === 0 && <div className="px-3 py-2 text-fg-muted">None mapped.</div>}
            {draft.images.filter((i) => i.name && i.fingerprint).map((i) => (
              <Row key={i.name} label={<span className="font-mono">{i.name}</span>}>
                <span className="font-mono">{i.fingerprint}</span>
              </Row>
            ))}
          </Section>
          <Section title="Sizes">
            {draft.sizes.filter((s) => s.name && s.type).length === 0 && <div className="px-3 py-2 text-fg-muted">None mapped.</div>}
            {draft.sizes.filter((s) => s.name && s.type).map((s) => (
              <Row key={s.name} label={<span className="font-mono">{s.name}</span>}>
                <span className="font-mono">{s.type}</span>
              </Row>
            ))}
          </Section>
        </>
      )}

      {draft.kind !== 'fake' && !cloud && (
        <>
          <Section title={draft.kind === 'incus' ? `Hosts (${draft.hosts.length})` : 'Cluster'}>
            {draft.kind === 'incus' && <Row label="Team placement">{draft.oneTeamPerHost ? 'One team per host; reject builds exceeding host count' : 'Round-robin (bridge hosts cannot share team subnets)'}</Row>}
            {draft.kind === 'incus' && (
              <Row label="Deploys per host">
                {draft.incusHostMaxConcurrency ? `${draft.incusHostMaxConcurrency} at once, depends_on roots first` : 'Unlimited'}
              </Row>
            )}
            {draft.hosts.map((h, i) => (
              <Row key={h.key} label={draft.kind === 'incus' ? `Host ${i + 1}` : 'Server'}>
                <div>
                  {h.connection?.credential.server_name || h.connection?.credential.api_url || h.legacy?.api_url || 'Saved connection'}
                </div>
                <div className="text-xs text-fg-muted">
                  {draft.kind === 'microcloud' && (
                    <>
                      project <span className="font-mono">{h.project || 'default'}</span> ·{' '}
                    </>
                  )}
                  pool <span className="font-mono">{h.storagePool || '—'}</span> · {draft.kind === 'incus' && h.networkType === 'bridge' ? 'native bridges' : draft.kind === 'incus' && h.networkType === 'vlan' ? 'existing VLAN bridges' : <>OVN uplink <span className="font-mono">{h.uplink || '—'}</span></>}
                </div>
              </Row>
            ))}
          </Section>

          {usesVLAN(draft) && (
            <Section title="VLAN Networks">
              {(draft.vlanRows ?? []).map((r) => {
                const seg = (t: number) => {
                  const s = resolveVLANRow(r, t)
                  return `${s.parent}${s.vlan ? ` VLAN ${s.vlan}` : ''}`
                }
                return (
                  <Row key={r.key} label={<span className="font-mono">{r.network || '—'}</span>}>
                    <div className="font-mono text-xs">
                      team 1 → {seg(1)} · team 2 → {seg(2)} · team 3 → {seg(3)}
                    </div>
                    <div className="text-xs text-fg-muted">
                      subnet <span className="font-mono">{r.cidr || '—'}</span> · gateway <span className="font-mono">{r.gateway || '.1'}</span>
                      {r.dns && <> · DNS <span className="font-mono">{r.dns}</span></>}
                      {r.mtu && <> · MTU {r.mtu}</>}
                    </div>
                  </Row>
                )
              })}
              <Row label="Default DNS">{draft.vlanDNS || 'None'}</Row>
            </Section>
          )}

          {draft.kind === 'microcloud' && draft.microcloudPublicAccess?.type === 'nic' && (
            <Section title="Public access — separate NIC">
              <Row label="Network">{draft.microcloudPublicAccess.network}</Row>
              <Row label="Subnet">{draft.microcloudPublicAccess.cidr}</Row>
              <Row label="Address pool">{draft.microcloudPublicAccess.ranges}</Row>
              <Row label="Default gateway">{draft.microcloudPublicAccess.gateway || 'Primary NIC'}</Row>
              <Row label="DNS">{draft.microcloudPublicAccess.dns?.join(', ') || 'Primary network'}</Row>
              <Row label="Guest MTU">{draft.microcloudPublicAccess.mtu || 'Inherited'}</Row>
              {draft.microcloudPublicAccess.routes?.map((r, i) => <Row key={i} label="Route">{r.to} via {r.via}</Row>)}
            </Section>
          )}

          <Section title="Images">
            {draft.images.length === 0 && <div className="px-3 py-2 text-fg-muted">None offered.</div>}
            {draft.images.map((i) => (
              <Row key={i.name} label={<span className="font-mono">{i.name}</span>}>
                {i.source === 'snapshot' ? (
                  <span>
                    copy of <span className="font-mono">{i.instance}/{i.snapshot}</span>
                    {i.sourceProject && <span className="text-xs text-fg-muted"> (project {i.sourceProject})</span>}
                  </span>
                ) : (
                  <span className="font-mono">{i.alias || shortFingerprint(i.fingerprint)}</span>
                )}{' '}
                <Badge tone={i.vm ? 'info' : 'neutral'}>{i.vm ? 'VM' : 'Container'}</Badge>
                {i.server && <span className="ml-1 text-xs text-fg-muted">downloaded on first use</span>}
              </Row>
            ))}
          </Section>

          <Section title="Sizes">
            {draft.sizes.map((s) => (
              <Row key={s.name} label={<span className="font-mono">{s.name}</span>}>
                {s.cpu} CPU{s.cpu === '1' ? '' : 's'} · {s.memory.replace('MiB', ' MB').replace('GiB', ' GB')}
              </Row>
            ))}
          </Section>

        </>
      )}
    </div>
  )
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div>
      <div className="mb-1.5 text-xs font-semibold uppercase tracking-wide text-fg-muted">{title}</div>
      <div className="card divide-y divide-border">{children}</div>
    </div>
  )
}

function Row({ label, children }: { label: React.ReactNode; children: React.ReactNode }) {
  return (
    <div className="flex gap-4 px-3 py-2">
      <div className="w-40 shrink-0 break-all text-fg-muted">{label}</div>
      <div className="min-w-0 flex-1 text-fg">{children}</div>
    </div>
  )
}
