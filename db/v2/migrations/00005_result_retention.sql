-- +goose Up
CREATE TABLE harvest_v2.result_retention (
    singleton boolean PRIMARY KEY CHECK (singleton),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    buffer_days integer NOT NULL CHECK (buffer_days BETWEEN 1 AND 90)
);

INSERT INTO harvest_v2.result_retention (singleton, buffer_days) VALUES (true, 14);

-- +goose Down
DROP TABLE harvest_v2.result_retention;
