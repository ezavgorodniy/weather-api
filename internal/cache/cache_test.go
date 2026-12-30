package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eko/gocache/lib/v4/store"

	"github.com/ezavgorodniy/weather-api/internal/weather"
)

// countingGeocoder counts calls and answers from a fixed table, or with err.
type countingGeocoder struct {
	calls     atomic.Int64
	locations map[string]weather.Location
	err       error
	// release, when set, holds every call until it is closed.
	release chan struct{}
	// sawCancelledContext records whether a call ran under a cancelled context.
	sawCancelledContext atomic.Bool
}

func (geocoder *countingGeocoder) Geocode(
	ctx context.Context, name string,
) (weather.Location, error) {
	geocoder.calls.Add(1)
	if geocoder.release != nil {
		<-geocoder.release
	}
	if ctx.Err() != nil {
		geocoder.sawCancelledContext.Store(true)
	}
	if geocoder.err != nil {
		return weather.Location{}, geocoder.err
	}
	location, found := geocoder.locations[name]
	if !found {
		return weather.Location{}, weather.ErrLocationNotFound
	}
	return location, nil
}

// countingFetcher counts calls and returns fixed conditions, or err.
type countingFetcher struct {
	calls atomic.Int64
	err   error
}

func (fetcher *countingFetcher) CurrentConditions(
	context.Context, float64, float64,
) (weather.Conditions, error) {
	fetcher.calls.Add(1)
	if fetcher.err != nil {
		return weather.Conditions{}, fetcher.err
	}
	return weather.Conditions{TemperatureCelsius: 11}, nil
}

// lookupLog records LookupRecorder calls.
type lookupLog struct {
	mutex sync.Mutex
	hits  map[string]int
	total map[string]int
}

func newLookupLog() *lookupLog {
	return &lookupLog{hits: make(map[string]int), total: make(map[string]int)}
}

func (log *lookupLog) record(_ context.Context, cacheName string, hit bool) {
	log.mutex.Lock()
	defer log.mutex.Unlock()
	log.total[cacheName]++
	if hit {
		log.hits[cacheName]++
	}
}

func (log *lookupLog) counts(cacheName string) (hits, total int) {
	log.mutex.Lock()
	defer log.mutex.Unlock()
	return log.hits[cacheName], log.total[cacheName]
}

func newTestStore(t *testing.T) store.StoreInterface {
	t.Helper()
	backingStore, closeStore, err := NewMemoryStore(100)
	if err != nil {
		t.Fatalf("NewMemoryStore() error = %v", err)
	}
	t.Cleanup(closeStore)
	return backingStore
}

var london = weather.Location{Name: "London", Latitude: 51.5, Longitude: -0.12}

// newTestGeocoder caches places for an hour and "not found" for notFoundTTL.
func newTestGeocoder(
	t *testing.T, next weather.Geocoder, notFoundTTL time.Duration, log *lookupLog,
) *CachingGeocoder {
	t.Helper()
	geocoder := NewCachingGeocoder(next, newTestStore(t), time.Hour, notFoundTTL, log.record)
	t.Cleanup(func() {
		if err := geocoder.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	return geocoder
}

func TestGeocoderCachesPlacesCaseInsensitively(t *testing.T) {
	next := &countingGeocoder{locations: map[string]weather.Location{"London": london}}
	log := newLookupLog()
	geocoder := newTestGeocoder(t, next, time.Hour, log)

	for _, name := range []string{"London", "london", "LONDON"} {
		location, err := geocoder.Geocode(context.Background(), name)
		if err != nil || location != london {
			t.Fatalf("Geocode(%q) = %+v, %v; want London", name, location, err)
		}
	}
	if calls := next.calls.Load(); calls != 1 {
		t.Errorf("provider called %d times, want 1", calls)
	}
	if hits, total := log.counts(NameGeocoding); hits != 2 || total != 3 {
		t.Errorf("recorded %d hits of %d lookups, want 2 of 3", hits, total)
	}
}

func TestGeocoderCachesNotFoundForItsOwnTTL(t *testing.T) {
	next := &countingGeocoder{}
	geocoder := newTestGeocoder(t, next, 50*time.Millisecond, newLookupLog())

	for range 2 {
		if _, err := geocoder.Geocode(context.Background(), "Atlantis"); !errors.Is(
			err, weather.ErrLocationNotFound) {
			t.Fatalf("Geocode() error = %v, want ErrLocationNotFound", err)
		}
	}
	if calls := next.calls.Load(); calls != 1 {
		t.Errorf("provider called %d times before expiry, want 1", calls)
	}

	time.Sleep(100 * time.Millisecond)
	_, _ = geocoder.Geocode(context.Background(), "Atlantis")
	if calls := next.calls.Load(); calls != 2 {
		t.Errorf("provider called %d times after expiry, want 2", calls)
	}
}

func TestGeocoderDoesNotCacheProviderFailures(t *testing.T) {
	next := &countingGeocoder{err: weather.ErrUpstreamUnavailable}
	geocoder := newTestGeocoder(t, next, time.Hour, newLookupLog())

	for range 2 {
		if _, err := geocoder.Geocode(context.Background(), "London"); !errors.Is(
			err, weather.ErrUpstreamUnavailable) {
			t.Fatalf("Geocode() error = %v, want ErrUpstreamUnavailable", err)
		}
	}
	if calls := next.calls.Load(); calls != 2 {
		t.Errorf("provider called %d times, want 2: failures must not be cached", calls)
	}
}

func TestConcurrentMissesShareOneProviderCall(t *testing.T) {
	const concurrentLookups = 20
	next := &countingGeocoder{
		locations: map[string]weather.Location{"London": london},
		release:   make(chan struct{}),
	}
	log := newLookupLog()
	geocoder := newTestGeocoder(t, next, time.Hour, log)

	var started, finished sync.WaitGroup
	for range concurrentLookups {
		started.Add(1)
		finished.Add(1)
		go func() {
			defer finished.Done()
			started.Done()
			if _, err := geocoder.Geocode(context.Background(), "London"); err != nil {
				t.Errorf("Geocode() error = %v", err)
			}
		}()
	}
	started.Wait()
	// Give the lookups time to join the first one's load before it completes.
	time.Sleep(50 * time.Millisecond)
	close(next.release)
	finished.Wait()

	if calls := next.calls.Load(); calls != 1 {
		t.Errorf("provider called %d times for %d concurrent lookups, want 1",
			calls, concurrentLookups)
	}
	if hits, total := log.counts(NameGeocoding); total != concurrentLookups ||
		hits != concurrentLookups-1 {
		t.Errorf("recorded %d hits of %d lookups, want %d of %d",
			hits, total, concurrentLookups-1, concurrentLookups)
	}
}

func TestLoadSurvivesTheCallerCancelling(t *testing.T) {
	next := &countingGeocoder{
		locations: map[string]weather.Location{"London": london},
		release:   make(chan struct{}),
	}
	geocoder := newTestGeocoder(t, next, time.Hour, newLookupLog())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = geocoder.Geocode(ctx, "London")
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	close(next.release)
	<-done

	if next.sawCancelledContext.Load() {
		t.Error("the provider call ran under the caller's cancelled context")
	}
	if _, err := geocoder.Geocode(context.Background(), "London"); err != nil ||
		next.calls.Load() != 1 {
		t.Errorf("after the cancelled caller, Geocode() err = %v with %d provider calls; "+
			"want the load's result cached", err, next.calls.Load())
	}
}

func TestConditionsFetcherCachesByCoordinates(t *testing.T) {
	next := &countingFetcher{}
	log := newLookupLog()
	fetcher := NewCachingConditionsFetcher(next, newTestStore(t), time.Hour, log.record)
	defer func() { _ = fetcher.Close() }()

	for range 2 {
		conditions, err := fetcher.CurrentConditions(context.Background(), 51.50853, -0.12574)
		if err != nil || conditions.TemperatureCelsius != 11 {
			t.Fatalf("CurrentConditions() = %+v, %v", conditions, err)
		}
	}
	if _, err := fetcher.CurrentConditions(context.Background(), 48.85, 2.35); err != nil {
		t.Fatalf("CurrentConditions() error = %v", err)
	}
	if calls := next.calls.Load(); calls != 2 {
		t.Errorf("provider called %d times for two places, want 2", calls)
	}
	if hits, total := log.counts(NameForecast); hits != 1 || total != 3 {
		t.Errorf("recorded %d hits of %d lookups, want 1 of 3", hits, total)
	}
}

func TestConditionsFetcherDoesNotCacheFailures(t *testing.T) {
	next := &countingFetcher{err: weather.ErrUpstreamTimeout}
	fetcher := NewCachingConditionsFetcher(next, newTestStore(t), time.Hour, newLookupLog().record)
	defer func() { _ = fetcher.Close() }()

	for range 2 {
		if _, err := fetcher.CurrentConditions(context.Background(), 1, 1); !errors.Is(
			err, weather.ErrUpstreamTimeout) {
			t.Fatalf("CurrentConditions() error = %v, want ErrUpstreamTimeout", err)
		}
	}
	if calls := next.calls.Load(); calls != 2 {
		t.Errorf("provider called %d times, want 2", calls)
	}
}

func TestCacheKeys(t *testing.T) {
	if key := locationKey("São Paulo").GetCacheKey(); key != "geocode:são paulo" {
		t.Errorf("location key = %q, want geocode:são paulo", key)
	}
	key := coordinatesKey{latitude: 51.508530001, longitude: -0.12574}.GetCacheKey()
	if key != "forecast:51.5085,-0.1257" {
		t.Errorf("coordinates key = %q, want forecast:51.5085,-0.1257", key)
	}
}

func TestNewMemoryStoreRejectsZeroEntries(t *testing.T) {
	if _, _, err := NewMemoryStore(0); err == nil {
		t.Error("NewMemoryStore(0) error = nil, want an error")
	}
}
