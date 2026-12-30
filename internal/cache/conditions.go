package cache

import (
	"context"
	"strconv"
	"time"

	"github.com/eko/gocache/lib/v4/cache"
	"github.com/eko/gocache/lib/v4/store"

	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// coordinateKeyDecimals is the precision of coordinates in cache keys: four decimal places
// is about 11 metres, far finer than a forecast grid cell.
const coordinateKeyDecimals = 4

// coordinatesKey is a coordinate pair used as a cache key.
type coordinatesKey struct {
	latitude  float64
	longitude float64
}

var _ cache.CacheKeyGenerator = coordinatesKey{}

// GetCacheKey formats the coordinates at a fixed precision, so the same place always has the
// same key.
func (key coordinatesKey) GetCacheKey() string {
	return "forecast:" +
		strconv.FormatFloat(key.latitude, 'f', coordinateKeyDecimals, 64) + "," +
		strconv.FormatFloat(key.longitude, 'f', coordinateKeyDecimals, 64)
}

// CachingConditionsFetcher caches a ConditionsFetcher's observations. Provider failures are
// not cached.
type CachingConditionsFetcher struct {
	loadable *cache.LoadableCache[weather.Conditions]
	record   LookupRecorder
}

var _ weather.ConditionsFetcher = (*CachingConditionsFetcher)(nil)

// NewCachingConditionsFetcher caches next's observations in backingStore for ttl. Call
// Close when done.
func NewCachingConditionsFetcher(
	next weather.ConditionsFetcher,
	backingStore store.StoreInterface,
	ttl time.Duration,
	record LookupRecorder,
) *CachingConditionsFetcher {
	load := func(ctx context.Context, key any) (weather.Conditions, []store.Option, error) {
		// The key is always a coordinatesKey: CurrentConditions is the only caller.
		coordinates, _ := key.(coordinatesKey)
		conditions, err := next.CurrentConditions(
			startLoad(ctx), coordinates.latitude, coordinates.longitude)
		if err != nil {
			return weather.Conditions{}, nil, err
		}
		return conditions, []store.Option{store.WithExpiration(ttl)}, nil
	}
	return &CachingConditionsFetcher{
		loadable: cache.NewLoadable(load, cache.New[weather.Conditions](backingStore)),
		record:   record,
	}
}

// CurrentConditions answers from the cache, or from the wrapped fetcher on a miss.
// Concurrent misses for the same coordinates share one provider call.
func (fetcher *CachingConditionsFetcher) CurrentConditions(
	ctx context.Context, latitude, longitude float64,
) (weather.Conditions, error) {
	conditions, loaded, err := lookup(ctx, fetcher.loadable,
		coordinatesKey{latitude: latitude, longitude: longitude})
	fetcher.record(ctx, NameForecast, !loaded)
	return conditions, err
}

// Close stops the cache's background writer after storing pending entries.
func (fetcher *CachingConditionsFetcher) Close() error {
	return fetcher.loadable.Close()
}
