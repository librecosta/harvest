-- +goose Up
ALTER TABLE harvest_v2.current_results ADD COLUMN partial boolean NOT NULL DEFAULT false;
ALTER TABLE harvest_v2.source_members ADD COLUMN dns_key text, ADD COLUMN rdap_key text;
CREATE INDEX source_members_dns_idx ON harvest_v2.source_members (product_source_id, dns_key) WHERE dns_key IS NOT NULL;
CREATE INDEX source_members_rdap_idx ON harvest_v2.source_members (rdap_key, product_source_id, dns_key) WHERE rdap_key IS NOT NULL;

UPDATE harvest_v2.network_policies SET cooldown_until = NULL WHERE class = 'web_http';

-- Keep the newest observation per registrable domain without rewriting result positions.
WITH existing AS (
    SELECT r.*, c.data->>'domain' AS domain
    FROM harvest_v2.current_results r JOIN harvest_v2.result_contents c USING (provider, content_hash)
    WHERE r.provider = 'web' AND r.section = 'rdap' AND c.data->>'domain' <> ''
)
INSERT INTO harvest_v2.current_results
(provider, source_key, section, condition_key, content_hash, observed_at, received_at, egress_region, position, egress_group)
SELECT DISTINCT ON (domain, condition_key)
    provider, domain, section, condition_key, content_hash, observed_at, received_at, egress_region, position, egress_group
FROM existing
ORDER BY domain, condition_key, observed_at DESC, position DESC
ON CONFLICT (provider, source_key, section, condition_key) DO UPDATE SET
    content_hash = EXCLUDED.content_hash, observed_at = EXCLUDED.observed_at,
    received_at = EXCLUDED.received_at, egress_region = EXCLUDED.egress_region,
    position = EXCLUDED.position, egress_group = EXCLUDED.egress_group;

DELETE FROM harvest_v2.current_results r USING harvest_v2.result_contents c
WHERE (r.provider, r.content_hash) = (c.provider, c.content_hash)
  AND r.provider = 'web' AND r.section = 'rdap' AND r.source_key <> c.data->>'domain';
