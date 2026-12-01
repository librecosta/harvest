-- +goose Up
CREATE TABLE harvest_v2.result_heads (
    provider text PRIMARY KEY CHECK (provider IN ('steam', 'web')),
    position bigint NOT NULL DEFAULT 0 CHECK (position >= 0),
    retained_through bigint NOT NULL DEFAULT 0 CHECK (retained_through BETWEEN 0 AND position)
);

INSERT INTO harvest_v2.result_heads (provider) VALUES ('steam'), ('web');

CREATE TABLE harvest_v2.result_contents (
    provider text NOT NULL REFERENCES harvest_v2.result_heads (provider),
    content_hash text NOT NULL CHECK (length(content_hash) = 64),
    data jsonb NOT NULL CHECK (jsonb_typeof(data) IN ('object', 'array')),
    PRIMARY KEY (provider, content_hash)
);

CREATE TABLE harvest_v2.current_results (
    provider text NOT NULL,
    source_key text NOT NULL,
    section text NOT NULL,
    condition_key text NOT NULL,
    content_hash text NOT NULL,
    observed_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    egress_region text NOT NULL,
    position bigint NOT NULL CHECK (position > 0),
    PRIMARY KEY (provider, source_key, section, condition_key),
    FOREIGN KEY (provider, content_hash) REFERENCES harvest_v2.result_contents (provider, content_hash)
);

CREATE INDEX current_results_content ON harvest_v2.current_results (provider, content_hash);

CREATE TABLE harvest_v2.result_buffer (
    provider text NOT NULL REFERENCES harvest_v2.result_heads (provider),
    position bigint NOT NULL CHECK (position > 0),
    source_key text NOT NULL,
    section text NOT NULL,
    condition_key text NOT NULL,
    operation text NOT NULL CHECK (operation IN ('updated', 'confirmed', 'sample', 'partial')),
    content_hash text NOT NULL,
    observed_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    egress_region text NOT NULL,
    PRIMARY KEY (provider, position),
    FOREIGN KEY (provider, content_hash) REFERENCES harvest_v2.result_contents (provider, content_hash)
);

CREATE INDEX result_buffer_content ON harvest_v2.result_buffer (provider, content_hash);
CREATE INDEX result_buffer_source ON harvest_v2.result_buffer (provider, source_key, position);

-- +goose Down
DROP TABLE harvest_v2.result_buffer;
DROP TABLE harvest_v2.current_results;
DROP TABLE harvest_v2.result_contents;
DROP TABLE harvest_v2.result_heads;
