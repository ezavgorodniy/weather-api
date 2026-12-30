---
type: explanation
audience: [reviewers, developers, operators]
---

# ADR 0011: Cache geocoding and forecasts with gocache

Status: accepted

## Context

Every lookup made two upstream calls, so latency, upstream load, and the Open-Meteo free-tier
quota all grew with traffic, and a client asking for random place names cost two calls each.
Item 2 of the assignment asks for caching. The cache must be bounded in memory, protect the
upstream when many requests miss at once, cache "no such place", and be able to move from
memory to a shared store such as Redis without rewriting it.

The [build-or-reuse audit](../reuse-audit.md) compared the Go caching libraries. In-memory
libraries such as ristretto, otter, ttlcache, golang-lru, bigcache, and freecache cannot move
to Redis. Of those that can, go-redis/cache has had no release since 2023, and
viccon/sturdyc has the richest features but needs a Redis adapter written and maintained
here. [eko/gocache](https://github.com/eko/gocache) has maintained store modules for Redis,
Valkey, Redis Cluster, rueidis, Memcache, and in-memory engines behind one interface.

## Decision

Use eko/gocache v4 (`lib/v4` and `store/ristretto/v4`), in `internal/cache`:

- Two decorators, `CachingGeocoder` and `CachingConditionsFetcher`, wrap the
  `weather.Geocoder` and `weather.ConditionsFetcher` interfaces, so the domain service and
  the HTTP layer are unchanged. Health probes bypass the cache.
- gocache's `LoadableCache` loads on a miss and coalesces concurrent misses for one key into
  a single upstream call. The load keeps the caller's trace but not its cancellation, so a
  client that disconnects does not fail the requests waiting on its load; the upstream
  client's own timeout still bounds it.
- Both caches share one ristretto store bounded to `CACHE_MAX_ENTRIES` (10,000) entries,
  evicting the least frequently used first.
- Places are cached for `CACHE_GEOCODING_TTL` (24 hours), "no such place" for
  `CACHE_NOT_FOUND_TTL` (1 hour), and current conditions for `CACHE_FORECAST_TTL`
  (10 minutes), inside Open-Meteo's 15-minute update interval. Upstream failures are never
  cached.
- Keys ignore case and Unicode normalization: the service normalizes locations to NFC, and
  the geocoding key is lower-cased. Forecast keys use coordinates to four decimal places.
- `weather_cache_lookups_total{cache, result}` counts hits and misses. gocache's own
  Prometheus metrics were not used: they publish running totals as a gauge, and its
  statistics are updated without synchronization, so reading them concurrently is a race.

## Consequences

- A repeated lookup is answered in about a millisecond without upstream calls, against about
  300 ms for a cold one.
- A cached forecast can be up to 10 minutes older than Open-Meteo's latest observation; the
  response's `observed_at` shows its age.
- Each replica has its own cache, so a fleet of N replicas can call upstream N times for one
  place. Moving to a shared cache means replacing `cache.NewMemoryStore` with a gocache Redis
  or Valkey store, plus a marshaler for the cached types; nothing else changes.
- Memory is bounded by entry count, not bytes; entries are small, a few hundred bytes each.
