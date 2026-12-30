-- One row per GET /weather/{location} response. Columns are sized to the caps the writer
-- applies, and the table is utf8mb4 so every Unicode character a client sends fits.
CREATE TABLE weather_lookups (
    id             BIGINT UNSIGNED   NOT NULL AUTO_INCREMENT,
    requested_at   DATETIME(3)       NOT NULL,
    request_id     VARCHAR(128)      NOT NULL,
    trace_id       CHAR(32)          NULL,
    location_query VARCHAR(400)      NOT NULL,
    status_code    SMALLINT UNSIGNED NOT NULL,
    duration_ms    DOUBLE            NOT NULL,
    response_body  JSON              NOT NULL,
    PRIMARY KEY (id),
    KEY weather_lookups_requested_at (requested_at)
) ENGINE = InnoDB DEFAULT CHARSET = utf8mb4 COLLATE = utf8mb4_0900_bin;
