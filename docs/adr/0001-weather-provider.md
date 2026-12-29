---
type: explanation
audience: [reviewers, developers]
---

# ADR 0001: Use Open-Meteo as the weather provider

Status: accepted

## Context

The service needs a free third-party API that returns current weather for a place a user names.
Reviewers run the project locally, and CI runs it on every push, so any setup step the provider
demands is paid by every reader and every pipeline.

The candidates were:

| Provider | API key | Location by name | Free tier |
|---|---|---|---|
| [Open-Meteo](https://open-meteo.com/en/docs) | None | Separate geocoding API | Non-commercial use, about 10,000 calls a day |
| [OpenWeather](https://openweathermap.org/api) | Required | Yes, in the weather call | 1,000 calls a day on One Call 3.0 |
| [WeatherAPI.com](https://www.weatherapi.com/docs/) | Required | Yes, in the weather call | 1 million calls a month |

## Decision

Use Open-Meteo. A lookup is two calls:

1. `GET https://geocoding-api.open-meteo.com/v1/search?name={location}&count=1` resolves the name
   to coordinates. An unknown name returns `200` with no `results` field.
2. `GET https://api.open-meteo.com/v1/forecast?latitude=…&longitude=…&current=…&timeformat=unixtime`
   returns current conditions. Invalid input returns `400` with `{"error": true, "reason": "…"}`.

## Consequences

- The project runs with no secrets, locally and in CI.
- Each lookup makes two upstream calls, so a lookup can fail in two places. The service reports
  them separately in errors and metrics, and the geocoding result is a natural cache candidate.
- The provider sits behind a `weather.Provider` interface, so a key-based provider can replace it
  without touching the HTTP layer.
- The free tier is for non-commercial use. A production deployment needs the paid API or a
  self-hosted Open-Meteo instance; the base URLs are configurable for that reason.
