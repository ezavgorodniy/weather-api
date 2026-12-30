// Package cache caches geocoding results and current conditions in front of the weather
// provider, using github.com/eko/gocache.
//
// The caches are decorators over weather.Geocoder and weather.ConditionsFetcher, so the
// domain and HTTP layers do not know they exist. They read and write a gocache store, which
// is in memory today; a Redis or Valkey store from gocache's store modules replaces it
// without changing anything else here.
package cache

import (
	"context"
	"fmt"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/eko/gocache/lib/v4/cache"
	"github.com/eko/gocache/lib/v4/store"
	ristrettostore "github.com/eko/gocache/store/ristretto/v4"
)

// Names of the caches, as reported to a LookupRecorder.
const (
	NameGeocoding = "geocoding"
	NameForecast  = "forecast"
)

// Ristretto sizing. Each entry costs 1, so MaxCost is the entry limit.
const (
	// countersPerEntry is ristretto's recommended ratio of frequency counters to entries,
	// which its admission policy needs to judge which entries are worth keeping.
	countersPerEntry = 10
	// bufferItems is ristretto's recommended Get buffer size.
	bufferItems = 64
	entryCost   = 1
)

// LookupRecorder is told about every cache lookup: which cache, and whether it was answered
// without calling the provider. A lookup that waited for another request's load counts as a
// hit, because it caused no upstream call.
type LookupRecorder func(ctx context.Context, cacheName string, hit bool)

// NewMemoryStore returns an in-memory store bounded to maxEntries. When it is full, the
// least valuable entries, by how often they are used, are evicted first. closeStore releases
// its background goroutines.
func NewMemoryStore(
	maxEntries int,
) (backingStore store.StoreInterface, closeStore func(), err error) {
	client, err := ristretto.NewCache(&ristretto.Config[string, any]{
		NumCounters: int64(maxEntries) * countersPerEntry,
		MaxCost:     int64(maxEntries),
		BufferItems: bufferItems,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("memory cache: %w", err)
	}
	// Ristretto applies writes asynchronously. Waiting for each one keeps a just-loaded entry
	// visible: gocache drops its in-flight copy right after the write. Writes happen on
	// gocache's background goroutine, so requests never wait for this.
	return ristrettostore.NewRistretto(client, store.WithCost(entryCost), store.WithSynchronousSet()),
		client.Close, nil
}

// loadMarkerKey is the context key for a loadMarker.
type loadMarkerKey struct{}

// loadMarker records whether a lookup had to call the provider.
type loadMarker struct {
	loaded bool
}

// lookup reads key through loadable and reports whether this call loaded it from the
// provider. gocache runs a load in the goroutine of the request that triggered it, so only
// that request's marker is set; requests that waited for the same load see a hit.
func lookup[T any](
	ctx context.Context, loadable *cache.LoadableCache[T], key any,
) (value T, loaded bool, err error) {
	marker := &loadMarker{}
	value, err = loadable.Get(context.WithValue(ctx, loadMarkerKey{}, marker), key)
	return value, marker.loaded, err
}

// startLoad marks the lookup in ctx as a miss and returns the context the provider call
// runs under. It keeps the caller's values, such as the trace, but not its cancellation:
// other requests may be waiting for this load, and the provider's own timeout bounds it.
func startLoad(ctx context.Context) context.Context {
	if marker, found := ctx.Value(loadMarkerKey{}).(*loadMarker); found {
		marker.loaded = true
	}
	return context.WithoutCancel(ctx)
}
