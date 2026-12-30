package lookuplog

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/trace"
)

// Column limits, matching the weather_lookups table. VARCHAR lengths count characters.
const (
	maxLocationQueryCharacters = 400
	maxRequestIDCharacters     = 128
	// maxResponseBodyBytes caps a stored response body. Real responses are under 1 KiB.
	maxResponseBodyBytes = 16 << 10
)

// Entry is one weather lookup response, as stored.
type Entry struct {
	RequestedAt time.Time
	RequestID   string
	// TraceID is empty when the request had no trace.
	TraceID       string
	LocationQuery string
	StatusCode    int
	Duration      time.Duration
	ResponseBody  []byte

	// SpanContext is the request's span, which the write's spans and logs join so they share
	// its trace. It is not stored.
	SpanContext trace.SpanContext
	// enqueuedAt is when the queue accepted the entry, to report how long it waited.
	enqueuedAt time.Time
}

// bounded returns entry with every value made safe for its column: text valid UTF-8 and
// within its length, and the body valid JSON within its size. Request data is untrusted, and
// a database in strict mode rejects a bad value while a lax one truncates it silently.
func (entry Entry) bounded() Entry {
	entry.LocationQuery = truncateCharacters(
		strings.ToValidUTF8(entry.LocationQuery, "�"), maxLocationQueryCharacters)
	entry.RequestID = truncateCharacters(
		strings.ToValidUTF8(entry.RequestID, "�"), maxRequestIDCharacters)
	entry.ResponseBody = storableBody(entry.ResponseBody)
	return entry
}

// truncateCharacters shortens value to at most maxCharacters characters.
func truncateCharacters(value string, maxCharacters int) string {
	if utf8.RuneCountInString(value) <= maxCharacters {
		return value
	}
	runes := []rune(value)
	return string(runes[:maxCharacters])
}

// storableBody returns body if it is valid JSON within maxResponseBodyBytes. Otherwise it
// returns a small JSON object saying why the body was not stored, because the column only
// accepts JSON.
func storableBody(body []byte) []byte {
	switch {
	case len(body) > maxResponseBodyBytes:
		return []byte(`{"not_stored":"too large","size_bytes":` + strconv.Itoa(len(body)) + `}`)
	case !json.Valid(body):
		return []byte(`{"not_stored":"not JSON","size_bytes":` + strconv.Itoa(len(body)) + `}`)
	default:
		return body
	}
}
