-- +goose Up
-- Incus vlan network mode (docs/builders/incus.md, "VLAN Networks"): how
-- content networks map onto the site's pre-existing host bridges and VLANs.
-- One mapping per builder config, shared by every incus_hosts entry whose
-- network_type is "vlan". Shape: {"dns_servers": [...], "networks": {"<content
-- network>": {"parent", "vlan", "vlan_step", "gateway", "dns_servers", "mtu"}}}.
ALTER TABLE builder_config ADD COLUMN incus_vlan_networks jsonb NOT NULL DEFAULT '{}'::jsonb;

-- The read-only MCP role sees builder settings (not credentials).
GRANT SELECT (incus_vlan_networks) ON builder_config TO laforge_mcp;

-- +goose Down
REVOKE SELECT (incus_vlan_networks) ON builder_config FROM laforge_mcp;
ALTER TABLE builder_config DROP COLUMN incus_vlan_networks;
