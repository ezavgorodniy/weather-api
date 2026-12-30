package cache

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/eko/gocache/lib/v4/cache"
	"github.com/eko/gocache/lib/v4/store"

	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// geocodeEntry is a cached geocoding answer: a place, or the fact that there is none.
type geocodeEntry struct {
	Location weather.Location
	NotFound bool
}

// locationKey is a location query used as a cache key.
type locationKey string

var _ cache.CacheKeyGenerator = locationKey("")

// GetCacheKey ignores case, because the provider's search does: "London" and "london" find
// the same place. Queries arrive already NFC-normalized by weather.Service.
func (key locationKey) GetCacheKey() string {
	return "geocode:" + strings.ToLower(string(key))
}

// CachingGeocoder caches a Geocoder's answers, including "no such place". Provider failures
// are not cached, so an outage ends as soon as the provider recovers.
type CachingGeocoder struct {
	loadable *cache.LoadableCache[geocodeEntry]
	record   LookupRecorder
}

var _ weather.Geocoder = (*CachingGeocoder)(nil)

// NewCachingGeocoder caches next's answers in backingStore: places for ttl, and "no such
// place" for notFoundTTL. Call Close when done.
func NewCachingGeocoder(
	next weather.Geocoder,
	backingStore store.StoreInterface,
	ttl, notFoundTTL time.Duration,
	record LookupRecorder,
) *CachingGeocoder {
	load := func(ctx context.Context, key any) (geocodeEntry, []store.Option, error) {
		// The key is always a locationKey: Geocode is the only caller.
		name, _ := key.(locationKey)
		location, err := next.Geocode(startLoad(ctx), string(name))
		switch {
		case errors.Is(err, weather.ErrLocationNotFound):
			return geocodeEntry{NotFound: true}, []store.Option{store.WithExpiration(notFoundTTL)}, nil
		case err != nil:
			return geocodeEntry{}, nil, err
		default:
			return geocodeEntry{Location: location}, []store.Option{store.WithExpiration(ttl)}, nil
		}
	}
	return &CachingGeocoder{
		loadable: cache.NewLoadable(load, cache.New[geocodeEntry](backingStore)),
		record:   record,
	}
}

// Geocode answers from the cache, or from the wrapped Geocoder on a miss. Concurrent misses
// for the same name share one provider call.
func (geocoder *CachingGeocoder) Geocode(
	ctx context.Context, name string,
) (weather.Location, error) {
	entry, loaded, err := lookup(ctx, geocoder.loadable, locationKey(name))
	geocoder.record(ctx, NameGeocoding, !loaded)
	if err != nil {
		return weather.Location{}, err
	}
	if entry.NotFound {
		return weather.Location{}, weather.ErrLocationNotFound
	}
	return entry.Location, nil
}

// Close stops the cache's background writer after storing pending entries.
func (geocoder *CachingGeocoder) Close() error {
	return geocoder.loadable.Close()
}
