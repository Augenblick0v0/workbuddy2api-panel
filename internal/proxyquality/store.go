package proxyquality

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Bucket names are the logical partitions described by the quality plan.
const (
	bucketMeta             = "meta"
	bucketJobs             = "jobs"
	bucketItems            = "items"
	bucketOperations       = "operations"
	bucketBudgets          = "budgets"
	bucketReports          = "reports"
	bucketReportIndex      = "report_index"
	bucketSummaries        = "summaries"
	bucketSlotMeta         = "slot_meta"
	bucketAlerts           = "alerts"
	bucketBusinessMinutes  = "business_minutes"
	bucketMetadataPreviews = "metadata_previews"
	bucketMonitorState     = "monitor_state"
)

const qualitySchema = "1"

var qualityBuckets = []string{
	bucketMeta, bucketJobs, bucketItems, bucketOperations, bucketBudgets,
	bucketReports, bucketReportIndex, bucketSummaries, bucketSlotMeta,
	bucketAlerts, bucketBusinessMinutes, bucketMetadataPreviews, bucketMonitorState,
}

// APIError is the only error shape the panel adapter translates to an HTTP
// response. BusyIDs is used by the single-flight conflict (409) and
// RetryAfter by budget or queue pressure (429).
type APIError struct {
	Status     int      `json:"status"`
	Code       string   `json:"code"`
	BusyIDs    []string `json:"busy_ids,omitempty"`
	RetryAfter int      `json:"retry_after,omitempty"`
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if len(e.BusyIDs) > 0 {
		return fmt.Sprintf("proxyquality: %s (%s)", e.Code, strings.Join(e.BusyIDs, ","))
	}
	return "proxyquality: " + e.Code
}

func apiError(status int, code string) *APIError { return &APIError{Status: status, Code: code} }

func apiErrorBusy(ids []string) *APIError {
	return &APIError{Status: 409, Code: "busy", BusyIDs: ids}
}

func apiErrorRetry(status int, code string, seconds int) *APIError {
	return &APIError{Status: status, Code: code, RetryAfter: seconds}
}

func asAPIError(err error) (*APIError, bool) {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae, true
	}
	return nil, false
}

type operationRecord struct {
	Kind     string          `json:"kind"`
	Hash     string          `json:"hash"`
	Response json.RawMessage `json:"response"`
	At       time.Time       `json:"at"`
}

type budgetRecord struct {
	Day           string `json:"day"`
	EchoReserved  int    `json:"echo_reserved"`
	EchoUsed      int    `json:"echo_used"`
	BytesReserved int64  `json:"bytes_reserved"`
	BytesUsed     int64  `json:"bytes_used"`
	BytesActual   int64  `json:"bytes_actual"`
}

func initStore(db *bolt.DB) error {
	return db.Update(func(tx *bolt.Tx) error {
		for _, name := range qualityBuckets {
			if _, err := tx.CreateBucketIfNotExists([]byte(name)); err != nil {
				return err
			}
		}
		meta := tx.Bucket([]byte(bucketMeta))
		if v := meta.Get([]byte("schema")); v != nil {
			if string(v) != qualitySchema {
				return fmt.Errorf("proxyquality: unsupported store schema %q", string(v))
			}
		} else if err := meta.Put([]byte("schema"), []byte(qualitySchema)); err != nil {
			return err
		}
		return nil
	})
}

func openQualityStore(path string) (*bolt.DB, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("proxyquality: empty store path")
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	if err := initStore(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// getJSON decodes a JSON record. The returned bool reports whether the key existed.
func getJSON(tx *bolt.Tx, bucket, key string, dst any) (bool, error) {
	b := tx.Bucket([]byte(bucket))
	if b == nil {
		return false, fmt.Errorf("proxyquality: missing bucket %q", bucket)
	}
	v := b.Get([]byte(key))
	if v == nil {
		return false, nil
	}
	if err := json.Unmarshal(v, dst); err != nil {
		return false, fmt.Errorf("proxyquality: decode %s/%s: %w", bucket, key, err)
	}
	return true, nil
}

func putJSON(tx *bolt.Tx, bucket, key string, v any) error {
	b := tx.Bucket([]byte(bucket))
	if b == nil {
		return fmt.Errorf("proxyquality: missing bucket %q", bucket)
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return b.Put([]byte(key), data)
}

func metaString(tx *bolt.Tx, key string) string {
	if v := tx.Bucket([]byte(bucketMeta)).Get([]byte(key)); v != nil {
		return string(v)
	}
	return ""
}

func metaPutString(tx *bolt.Tx, key, value string) error {
	return tx.Bucket([]byte(bucketMeta)).Put([]byte(key), []byte(value))
}

func metaInt(tx *bolt.Tx, key string) int64 {
	s := metaString(tx, key)
	if s == "" {
		return 0
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func metaPutInt(tx *bolt.Tx, key string, n int64) error {
	return metaPutString(tx, key, strconv.FormatInt(n, 10))
}

func randomToken(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand is allowed to fail only on broken platforms; fall back to
		// a time-derived token so the service still makes progress.
		return fmt.Sprintf("%s%x", prefix, time.Now().UnixNano())
	}
	return prefix + hex.EncodeToString(b[:])
}

func shortHash(v any) string {
	data, _ := json.Marshal(v)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func dayKey(t time.Time) string { return t.UTC().Format("2006-01-02") }

func nextUTCMidnight(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
}

func retryAfterSeconds(t time.Time) int {
	d := nextUTCMidnight(t).Sub(t.UTC())
	if d <= 0 {
		return 1
	}
	s := int((d + time.Second - 1) / time.Second)
	if s < 1 {
		s = 1
	}
	return s
}

func (b budgetRecord) valid() bool {
	// Validate against the registry's absolute limits, not today's possibly
	// reduced settings. Subtractions avoid overflow on corrupted counters.
	const maxEcho = 1_000_000
	const maxBytes = 1_000_000 * bytesPerMiB
	_, err := time.Parse("2006-01-02", b.Day)
	return err == nil && b.EchoUsed >= 0 && b.EchoReserved >= 0 && b.EchoReserved <= maxEcho-b.EchoUsed &&
		b.BytesUsed >= 0 && b.BytesReserved >= 0 && b.BytesReserved <= maxBytes-b.BytesUsed &&
		b.BytesActual >= 0 && b.BytesActual <= b.BytesUsed
}

func loadBudget(tx *bolt.Tx, day string) (budgetRecord, error) {
	// Missing or null fields must not be silently decoded as free quota.
	var raw struct {
		Day           string `json:"day"`
		EchoReserved  *int   `json:"echo_reserved"`
		EchoUsed      *int   `json:"echo_used"`
		BytesReserved *int64 `json:"bytes_reserved"`
		BytesUsed     *int64 `json:"bytes_used"`
		BytesActual   *int64 `json:"bytes_actual"`
	}
	ok, err := getJSON(tx, bucketBudgets, day, &raw)
	if err == nil && !ok {
		return budgetRecord{Day: day}, nil
	}
	if err != nil || raw.Day != day || raw.EchoReserved == nil || raw.EchoUsed == nil ||
		raw.BytesReserved == nil || raw.BytesUsed == nil || raw.BytesActual == nil {
		return budgetRecord{}, apiError(503, "budget_unavailable")
	}
	b := budgetRecord{Day: day, EchoReserved: *raw.EchoReserved, EchoUsed: *raw.EchoUsed,
		BytesReserved: *raw.BytesReserved, BytesUsed: *raw.BytesUsed, BytesActual: *raw.BytesActual}
	if !b.valid() {
		return budgetRecord{}, apiError(503, "budget_unavailable")
	}
	return b, nil
}

func saveBudget(tx *bolt.Tx, b budgetRecord) error {
	if !b.valid() {
		return apiError(503, "budget_unavailable")
	}
	return putJSON(tx, bucketBudgets, b.Day, b)
}

func truncateToMinute(t time.Time) time.Time {
	return t.UTC().Truncate(time.Minute)
}

func cloneStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneReport(r *Report) *Report {
	if r == nil {
		return nil
	}
	cp := *r
	if r.Exits == nil {
		cp.Exits = []Exit{}
	} else {
		cp.Exits = append([]Exit(nil), r.Exits...)
	}
	if r.Warnings == nil {
		cp.Warnings = []string{}
	} else {
		cp.Warnings = append([]string(nil), r.Warnings...)
	}
	if r.Samples != nil {
		cp.Samples = append([]Sample(nil), r.Samples...)
	}
	return &cp
}

// trimReport makes the compact Report stored in slot summaries and job items.
// Samples are intentionally omitted; other slices are normalised to [].
func trimReport(r *Report) *Report {
	cp := cloneReport(r)
	if cp == nil {
		return nil
	}
	cp.Samples = nil
	return cp
}
