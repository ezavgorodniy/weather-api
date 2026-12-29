---
type: reference
audience: [users, reviewers]
---

# API reference

All responses are JSON with `Content-Type: application/json`. A wrong method on a known path
returns `405`, and an unknown path returns `404` with a plain-text body.

## GET /weather/{location}

Returns the current weather for the best match of `location`, a place name such as `London`
or `São Paulo` (URL-encoded). Surrounding whitespace is ignored; the name must be 1 to 100
characters with no control characters.

```json
{
  "location": {
    "name": "London",
    "region": "England",
    "country": "United Kingdom",
    "latitude": 51.50853,
    "longitude": -0.12574,
    "timezone": "Europe/London"
  },
  "current": {
    "observed_at": "2026-12-29T22:30:00Z",
    "temperature_celsius": 11,
    "apparent_temperature_celsius": 7.3,
    "relative_humidity_percent": 77,
    "wind_speed_kmh": 20.5,
    "wind_direction_degrees": 228,
    "weather_code": 3,
    "description": "Overcast"
  }
}
```

`region` is omitted when the provider has none. `weather_code` is a WMO 4677 code;
`description` is its English meaning, or `Unknown`.

Errors share one shape:

```json
{"error": {"code": "location_not_found", "message": "no place matches the requested location"}}
```

| Status | `code` | Cause |
|---|---|---|
| 400 | `invalid_location` | Empty, overlong, or control-character location |
| 404 | `location_not_found` | No place matches the name |
| 502 | `upstream_unavailable` | Open-Meteo failed or returned an unusable response |
| 504 | `upstream_timeout` | Open-Meteo did not answer within `UPSTREAM_TIMEOUT` |
| 500 | `internal_error` | Any other failure |

## GET /livez

Liveness. Returns `200` with `{"status":"ok"}` while the process serves HTTP. It checks
nothing external.

## GET /health

Dependency health. Returns `200` when both Open-Meteo endpoints are up, and `503` when either
is down or not yet probed:

```json
{
  "status": "up",
  "dependencies": {
    "open_meteo_geocoding": {"status": "up", "checked_at": "2026-12-29T23:43:26Z"},
    "open_meteo_forecast": {"status": "up", "checked_at": "2026-12-29T23:43:26Z"}
  }
}
```

`status` is `up`, `down`, or `unknown`. A dependency's `error` holds its latest probe failure.

## GET /ready

Readiness. Returns `200` with `{"status":"ok"}`, or `503` with `{"status":"draining"}` during
shutdown or `{"status":"dependencies_unavailable"}` while `/health` is not up.

## GET /metrics

Prometheus text exposition. See the [observability reference](observability.md).
