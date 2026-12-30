-- name: InsertLookup :exec
INSERT INTO weather_lookups (
    requested_at, request_id, trace_id, location_query, status_code, duration_ms, response_body
) VALUES (?, ?, ?, ?, ?, ?, ?);
