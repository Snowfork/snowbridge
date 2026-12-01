package ofac

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsBannedDisabled(t *testing.T) {
	o := New(Config{Enabled: false})
	banned, err := o.IsBanned("0xabc", []string{"0xdef"})
	if err != nil || banned {
		t.Fatalf("disabled OFAC should no-op, got banned=%v err=%v", banned, err)
	}
}

func TestIsBannedCachesCleanAndSanctioned(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost {
			t.Errorf("method=%s", r.Method)
		}
		var req []screenRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
			http.Error(w, "bad json", 400)
			return
		}
		out := make([]screenResponse, 0, len(req))
		for _, item := range req {
			out = append(out, screenResponse{
				Address:      item.Address,
				IsSanctioned: normalizeAddress(item.Address) == "0xbad",
			})
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()

	o := New(Config{Enabled: true, CacheTTL: time.Hour})
	o.endpoint = srv.URL
	o.client = srv.Client()

	banned, err := o.IsBanned("0xBAD", []string{"0xGood"})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !banned {
		t.Fatal("expected banned source")
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d want 1", calls.Load())
	}

	banned, err = o.IsBanned("0xbad", []string{"0xgood"})
	if err != nil || !banned {
		t.Fatalf("cached sanctioned miss: banned=%v err=%v", banned, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("sanctioned cache should skip network, calls=%d", calls.Load())
	}

	banned, err = o.IsBanned("", []string{"0xGood"})
	if err != nil || banned {
		t.Fatalf("clean address: banned=%v err=%v", banned, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("clean cache should skip network, calls=%d", calls.Load())
	}
}

func TestIsBannedCleanCacheExpires(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`[{"address":"0xgood","isSanctioned":false}]`))
	}))
	defer srv.Close()

	now := time.Unix(1_700_000_000, 0)
	o := New(Config{Enabled: true, CacheTTL: time.Minute})
	o.endpoint = srv.URL
	o.client = srv.Client()
	o.now = func() time.Time { return now }

	if _, err := o.IsBanned("0xgood", nil); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute + time.Second)
	if _, err := o.IsBanned("0xgood", nil); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls=%d want 2 after TTL expiry", calls.Load())
	}
}

func TestIsBannedHTTPErrorFailClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Access restricted", http.StatusForbidden)
	}))
	defer srv.Close()

	o := New(Config{Enabled: true})
	o.endpoint = srv.URL
	o.client = srv.Client()

	banned, err := o.IsBanned("0xabc", nil)
	if err == nil || !banned {
		t.Fatalf("want fail-closed banned+err, got banned=%v err=%v", banned, err)
	}
}

func TestIsBannedBatchesAddresses(t *testing.T) {
	var got []screenRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`[{"address":"0xaaa","isSanctioned":false},{"address":"0xbbb","isSanctioned":false}]`))
	}))
	defer srv.Close()

	o := New(Config{Enabled: true})
	o.endpoint = srv.URL
	o.client = srv.Client()

	banned, err := o.IsBanned("0xAaA", []string{"0xBbB", "0xaaa"})
	if err != nil || banned {
		t.Fatalf("banned=%v err=%v", banned, err)
	}
	if len(got) != 2 {
		t.Fatalf("batch size=%d want 2 (deduped)", len(got))
	}
}

func TestIsBannedPartialResponseFailClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		// Empty body must not mark requested addresses as clean.
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	o := New(Config{Enabled: true})
	o.endpoint = srv.URL
	o.client = srv.Client()

	banned, err := o.IsBanned("0xabc", nil)
	if err == nil || !banned {
		t.Fatalf("want fail-closed banned+err on missing address, got banned=%v err=%v", banned, err)
	}
}

func TestIsBannedRateLimitCooldown(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "120")
			http.Error(w, `Number of requests exceeded limit. Wait 120 second(s) and try again.`, http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"address":"0xabc","isSanctioned":false}]`))
	}))
	defer srv.Close()

	now := time.Unix(1_700_000_000, 0)
	o := New(Config{Enabled: true})
	o.endpoint = srv.URL
	o.client = srv.Client()
	o.now = func() time.Time { return now }

	banned, err := o.IsBanned("0xabc", nil)
	if err == nil || !banned {
		t.Fatalf("want fail-closed on 429, got banned=%v err=%v", banned, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("429 must not immediate-retry, calls=%d want 1", calls.Load())
	}

	banned, err = o.IsBanned("0xabc", nil)
	if err == nil || !banned {
		t.Fatalf("want fail-closed during cooldown, got banned=%v err=%v", banned, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("cooldown must skip network, calls=%d want 1", calls.Load())
	}

	now = now.Add(2*time.Minute + time.Second)
	banned, err = o.IsBanned("0xabc", nil)
	if err != nil || banned {
		t.Fatalf("after cooldown: banned=%v err=%v", banned, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls=%d want 2 after cooldown", calls.Load())
	}
}

func TestIsBannedRetriesServerError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n < 3 {
			http.Error(w, "upstream", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"address":"0xabc","isSanctioned":false}]`))
	}))
	defer srv.Close()

	o := New(Config{Enabled: true})
	o.endpoint = srv.URL
	o.client = srv.Client()

	banned, err := o.IsBanned("0xabc", nil)
	if err != nil || banned {
		t.Fatalf("banned=%v err=%v", banned, err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls=%d want 3", calls.Load())
	}
}

func TestParseWaitDuration(t *testing.T) {
	d, ok := parseWaitDuration([]byte(`Wait 86400 second(s) and try again.`))
	if !ok || d != 24*time.Hour {
		t.Fatalf("got %v ok=%v", d, ok)
	}
	if _, ok := parseWaitDuration([]byte(`no wait here`)); ok {
		t.Fatal("expected miss")
	}
}

func TestPersistentCacheSurvivesRestart(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[
			{"address":"0xbad","isSanctioned":true},
			{"address":"0xgood","isSanctioned":false}
		]`))
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "ofac.db")
	o1 := New(Config{Enabled: true, CacheTTL: time.Hour, CachePath: path})
	o1.endpoint = srv.URL
	o1.client = srv.Client()
	defer o1.Close()

	banned, err := o1.IsBanned("0xBAD", []string{"0xGood"})
	if err != nil || !banned {
		t.Fatalf("first screen: banned=%v err=%v", banned, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d want 1", calls.Load())
	}
	o1.Close()

	o2 := New(Config{Enabled: true, CacheTTL: time.Hour, CachePath: path})
	o2.endpoint = srv.URL
	o2.client = srv.Client()
	defer o2.Close()

	banned, err = o2.IsBanned("0xbad", []string{"0xgood"})
	if err != nil || !banned {
		t.Fatalf("after restart: banned=%v err=%v", banned, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("persistent cache should skip network, calls=%d", calls.Load())
	}
}

func TestPersistentSanctionedNeverExpires(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"address":"0xbad","isSanctioned":true}]`))
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "ofac.db")
	now := time.Unix(1_700_000_000, 0)
	o := New(Config{Enabled: true, CacheTTL: time.Minute, CachePath: path})
	o.endpoint = srv.URL
	o.client = srv.Client()
	o.now = func() time.Time { return now }
	defer o.Close()

	if _, err := o.IsBanned("0xbad", nil); err != nil {
		t.Fatal(err)
	}
	o.Close()

	now = now.Add(365 * 24 * time.Hour)
	o2 := New(Config{Enabled: true, CacheTTL: time.Minute, CachePath: path})
	o2.endpoint = srv.URL
	o2.client = srv.Client()
	o2.now = func() time.Time { return now }
	defer o2.Close()

	banned, err := o2.IsBanned("0xbad", nil)
	if err != nil || !banned {
		t.Fatalf("sanctioned must not expire: banned=%v err=%v", banned, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d want 1", calls.Load())
	}
}

func TestPersistentCooldownSurvivesRestart(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "120")
		http.Error(w, `Wait 120 second(s)`, http.StatusTooManyRequests)
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "ofac.db")
	now := time.Unix(1_700_000_000, 0)
	o1 := New(Config{Enabled: true, CachePath: path})
	o1.endpoint = srv.URL
	o1.client = srv.Client()
	o1.now = func() time.Time { return now }
	defer o1.Close()

	banned, err := o1.IsBanned("0xabc", nil)
	if err == nil || !banned {
		t.Fatalf("want fail-closed on 429, got banned=%v err=%v", banned, err)
	}
	o1.Close()

	o2 := New(Config{Enabled: true, CachePath: path})
	o2.endpoint = srv.URL
	o2.client = srv.Client()
	o2.now = func() time.Time { return now }
	defer o2.Close()

	banned, err = o2.IsBanned("0xabc", nil)
	if err == nil || !banned {
		t.Fatalf("want fail-closed from restored cooldown, got banned=%v err=%v", banned, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("restored cooldown must skip network, calls=%d", calls.Load())
	}
}

func TestCacheStatsHitRate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[
			{"address":"0xaaa","isSanctioned":false},
			{"address":"0xbbb","isSanctioned":false}
		]`))
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "ofac.db")
	o1 := New(Config{Enabled: true, CacheTTL: time.Hour, CachePath: path})
	o1.endpoint = srv.URL
	o1.client = srv.Client()
	defer o1.Close()

	if _, err := o1.IsBanned("0xaaa", []string{"0xbbb"}); err != nil {
		t.Fatal(err)
	}
	s := o1.Stats()
	if s.MemHits != 0 || s.StoreHits != 0 || s.Misses != 2 || s.HitRate() != 0 {
		t.Fatalf("after cold lookup: got %+v rate=%v", s, s.HitRate())
	}

	if _, err := o1.IsBanned("0xaaa", []string{"0xbbb"}); err != nil {
		t.Fatal(err)
	}
	s = o1.Stats()
	if s.MemHits != 2 || s.StoreHits != 0 || s.Misses != 2 || s.HitRate() != 0.5 {
		t.Fatalf("after mem hit: got %+v rate=%v", s, s.HitRate())
	}
	o1.Close()

	o2 := New(Config{Enabled: true, CacheTTL: time.Hour, CachePath: path})
	o2.endpoint = srv.URL
	o2.client = srv.Client()
	defer o2.Close()

	if _, err := o2.IsBanned("0xaaa", []string{"0xbbb"}); err != nil {
		t.Fatal(err)
	}
	s = o2.Stats()
	if s.MemHits != 0 || s.StoreHits != 2 || s.Misses != 0 || s.HitRate() != 1 {
		t.Fatalf("after sqlite hit: got %+v rate=%v", s, s.HitRate())
	}
}

func TestCacheStatsCooldownSkip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		http.Error(w, `Wait 120 second(s)`, http.StatusTooManyRequests)
	}))
	defer srv.Close()

	now := time.Unix(1_700_000_000, 0)
	o := New(Config{Enabled: true})
	o.endpoint = srv.URL
	o.client = srv.Client()
	o.now = func() time.Time { return now }

	if banned, err := o.IsBanned("0xabc", nil); err == nil || !banned {
		t.Fatalf("want fail-closed on 429, got banned=%v err=%v", banned, err)
	}
	if banned, err := o.IsBanned("0xabc", nil); err == nil || !banned {
		t.Fatalf("want fail-closed during cooldown, got banned=%v err=%v", banned, err)
	}
	s := o.Stats()
	if s.Misses != 1 || s.CooldownSkips != 1 || s.Total() != 2 || s.HitRate() != 0 {
		t.Fatalf("got %+v rate=%v", s, s.HitRate())
	}
}

func TestCrossProcessCooldownSharedViaSQLite(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "120")
		http.Error(w, `Wait 120 second(s)`, http.StatusTooManyRequests)
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "ofac.db")
	now := time.Unix(1_700_000_000, 0)

	// Both processes start before either sees a 429.
	o1 := New(Config{Enabled: true, CachePath: path})
	o1.endpoint = srv.URL
	o1.client = srv.Client()
	o1.now = func() time.Time { return now }
	defer o1.Close()

	o2 := New(Config{Enabled: true, CachePath: path})
	o2.endpoint = srv.URL
	o2.client = srv.Client()
	o2.now = func() time.Time { return now }
	defer o2.Close()

	if banned, err := o1.IsBanned("0xabc", nil); err == nil || !banned {
		t.Fatalf("o1 want fail-closed on 429, got banned=%v err=%v", banned, err)
	}
	if banned, err := o2.IsBanned("0xdef", nil); err == nil || !banned {
		t.Fatalf("o2 want fail-closed from shared cooldown, got banned=%v err=%v", banned, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("shared SQLite cooldown must skip sibling TRM call, calls=%d", calls.Load())
	}
}
