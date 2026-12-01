package ofac

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

const (
	defaultEndpoint = "https://api.trmlabs.com/public/v1/sanctions/screening"
	// Clean (not sanctioned) results are cached this long when CacheTTL is unset.
	defaultCacheTTL = 7 * 24 * time.Hour
	httpTimeout     = 5 * time.Second
	fetchAttempts   = 3
	fetchRetryWait  = 200 * time.Millisecond
	// Floor when TRM returns 429 without a usable Wait / Retry-After.
	defaultRateLimitCooldown = time.Minute
	maxRateLimitCooldown     = 24 * time.Hour
)

// Config configures the TRM Sanctions Screening client.
// ApiKey is optional: the public endpoint works without a key (lower rate
// limits); a TRM sanctions API key raises those limits.
type Config struct {
	Enabled  bool
	ApiKey   string
	CacheTTL time.Duration
	// CachePath is a SQLite file shared across relayer processes (e.g. both
	// fastpaths). Empty keeps an in-memory cache only.
	CachePath string
}

type Stats struct {
	MemHits       uint64
	StoreHits     uint64
	Misses        uint64
	CooldownSkips uint64
}

func (s Stats) Total() uint64 {
	return s.MemHits + s.StoreHits + s.Misses + s.CooldownSkips
}

func (s Stats) HitRate() float64 {
	total := s.Total()
	if total == 0 {
		return 0
	}
	return float64(s.MemHits+s.StoreHits) / float64(total)
}

type OFAC struct {
	enabled  bool
	apiKey   string
	endpoint string
	cacheTTL time.Duration
	client   *http.Client
	now      func() time.Time
	store    *store

	mu            sync.Mutex
	cache         map[string]cacheEntry
	cooldownUntil time.Time // no TRM calls until this instant (429)
	stats         Stats
}

type cacheEntry struct {
	banned    bool
	expiresAt time.Time // zero means no expiry (sanctioned hits)
}

type screenRequest struct {
	Address string `json:"address"`
}

type screenResponse struct {
	Address      string `json:"address"`
	IsSanctioned bool   `json:"isSanctioned"`
}

func New(cfg Config) *OFAC {
	ttl := cfg.CacheTTL
	if ttl <= 0 {
		ttl = defaultCacheTTL
	}
	o := &OFAC{
		enabled:  cfg.Enabled,
		apiKey:   cfg.ApiKey,
		endpoint: defaultEndpoint,
		cacheTTL: ttl,
		client:   &http.Client{Timeout: httpTimeout},
		now:      time.Now,
		cache:    make(map[string]cacheEntry),
	}
	if cfg.CachePath != "" {
		st, err := openStore(cfg.CachePath)
		if err != nil {
			log.WithError(err).WithField("path", cfg.CachePath).
				Error("OFAC persistent cache open failed; continuing memory-only")
		} else {
			o.store = st
			if until, err := st.getCooldownUntil(); err != nil {
				log.WithError(err).Warn("OFAC persistent cooldown load failed")
			} else if !until.IsZero() {
				o.cooldownUntil = until
				if o.now().Before(until) {
					log.WithField("until", until.UTC().Format(time.RFC3339)).
						Info("OFAC restored rate-limit cooldown from cache")
				}
			}
		}
	}
	return o
}

func (o *OFAC) Close() {
	if o == nil {
		return
	}
	o.mu.Lock()
	st := o.store
	o.store = nil
	o.mu.Unlock()
	st.close()
}

func (o *OFAC) Stats() Stats {
	if o == nil {
		return Stats{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.stats
}

func (o *OFAC) recordStats(memHits, storeHits, misses, cooldownSkips uint64) {
	o.mu.Lock()
	o.stats.MemHits += memHits
	o.stats.StoreHits += storeHits
	o.stats.Misses += misses
	o.stats.CooldownSkips += cooldownSkips
	s := o.stats
	o.mu.Unlock()

	log.WithFields(log.Fields{
		"memHits":       memHits,
		"storeHits":     storeHits,
		"misses":        misses,
		"cooldownSkips": cooldownSkips,
		"totalHits":     s.MemHits + s.StoreHits,
		"totalLookups":  s.Total(),
		"hitRate":       fmt.Sprintf("%.1f%%", s.HitRate()*100),
	}).Info("OFAC cache stats")
}

// IsBanned reports whether source or any destination is sanctioned.
// On provider errors it returns (true, err) so callers fail closed.
func (o *OFAC) IsBanned(source string, destinations []string) (bool, error) {
	if o == nil || !o.enabled {
		return false, nil
	}

	addrs := make([]string, 0, 1+len(destinations))
	if source != "" {
		addrs = append(addrs, source)
	}
	for _, destination := range destinations {
		if destination != "" {
			addrs = append(addrs, destination)
		}
	}
	if len(addrs) == 0 {
		return false, nil
	}

	results, err := o.screen(addrs)
	if err != nil {
		return true, err
	}

	if source != "" && results[normalizeAddress(source)] {
		log.WithField("source", source).Warn("found ofac banned source address")
		return true, nil
	}
	for _, destination := range destinations {
		if destination != "" && results[normalizeAddress(destination)] {
			log.WithField("destination", destination).Warn("found ofac banned destination address")
			return true, nil
		}
	}
	return false, nil
}

func (o *OFAC) screen(addresses []string) (map[string]bool, error) {
	out := make(map[string]bool, len(addresses))
	var missing []string
	seen := make(map[string]struct{}, len(addresses))

	var memHits, storeHits uint64
	now := o.now()
	o.mu.Lock()
	st := o.store
	for _, addr := range addresses {
		key := normalizeAddress(addr)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		if entry, ok := o.cache[key]; ok && (entry.expiresAt.IsZero() || now.Before(entry.expiresAt)) {
			out[key] = entry.banned
			memHits++
			continue
		}
		missing = append(missing, addr)
	}
	o.mu.Unlock()

	if len(missing) > 0 && st != nil {
		keys := make([]string, len(missing))
		for i, addr := range missing {
			keys[i] = normalizeAddress(addr)
		}
		stored, err := st.getMany(keys, now)
		if err != nil {
			log.WithError(err).Warn("OFAC persistent cache read failed")
		} else if len(stored) > 0 {
			stillMissing := make([]string, 0, len(missing))
			o.mu.Lock()
			for _, addr := range missing {
				key := normalizeAddress(addr)
				if entry, ok := stored[key]; ok {
					o.cache[key] = entry
					out[key] = entry.banned
					storeHits++
					continue
				}
				stillMissing = append(stillMissing, addr)
			}
			o.mu.Unlock()
			missing = stillMissing
		}
	}

	if len(missing) == 0 {
		o.recordStats(memHits, storeHits, 0, 0)
		return out, nil
	}

	o.mu.Lock()
	until := o.cooldownUntil
	o.mu.Unlock()
	if st != nil && (until.IsZero() || !now.Before(until)) {
		if storedUntil, err := st.getCooldownUntil(); err != nil {
			log.WithError(err).Warn("OFAC persistent cooldown read failed")
		} else if storedUntil.After(until) {
			o.mu.Lock()
			if storedUntil.After(o.cooldownUntil) {
				o.cooldownUntil = storedUntil
			}
			until = o.cooldownUntil
			o.mu.Unlock()
		}
	}
	if !until.IsZero() && now.Before(until) {
		o.recordStats(memHits, storeHits, 0, uint64(len(missing)))
		return nil, fmt.Errorf("TRM sanctions API rate-limited until %s", until.UTC().Format(time.RFC3339))
	}

	misses := uint64(len(missing))
	fetched, err := o.fetch(missing)
	if err != nil {
		o.recordStats(memHits, storeHits, misses, 0)
		return nil, err
	}

	now = o.now()
	persist := make(map[string]cacheEntry, len(fetched))
	o.mu.Lock()
	for key, banned := range fetched {
		out[key] = banned
		entry := cacheEntry{banned: banned}
		if !banned {
			entry.expiresAt = now.Add(o.cacheTTL)
		}
		o.cache[key] = entry
		persist[key] = entry
	}
	o.mu.Unlock()

	if st != nil {
		if err := st.putMany(persist); err != nil {
			log.WithError(err).Warn("OFAC persistent cache write failed")
		}
	}

	o.recordStats(memHits, storeHits, misses, 0)
	return out, nil
}

func (o *OFAC) fetch(addresses []string) (map[string]bool, error) {
	body := make([]screenRequest, 0, len(addresses))
	for _, addr := range addresses {
		body = append(body, screenRequest{Address: addr})
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for attempt := 1; attempt <= fetchAttempts; attempt++ {
		out, retryable, err := o.fetchOnce(payload)
		if err == nil {
			for _, addr := range addresses {
				key := normalizeAddress(addr)
				if _, ok := out[key]; !ok {
					return nil, fmt.Errorf("TRM sanctions response missing address %s", key)
				}
			}
			return out, nil
		}
		lastErr = err
		if !retryable || attempt == fetchAttempts {
			break
		}
		time.Sleep(fetchRetryWait)
	}
	return nil, lastErr
}

func (o *OFAC) fetchOnce(payload []byte) (map[string]bool, bool, error) {
	req, err := http.NewRequest(http.MethodPost, o.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if o.apiKey != "" {
		// TRM organization API keys use HTTP Basic with an empty password.
		req.SetBasicAuth(o.apiKey, "")
	}

	resp, err := o.client.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, true, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusTooManyRequests {
			o.setRateLimitCooldown(resp, respBody)
			// Do not burn the free daily budget with immediate retries.
			return nil, false, fmt.Errorf("TRM sanctions API HTTP %d: %s", resp.StatusCode, truncateForLog(respBody))
		}
		retryable := resp.StatusCode >= 500
		return nil, retryable, fmt.Errorf("TRM sanctions API HTTP %d: %s", resp.StatusCode, truncateForLog(respBody))
	}

	var results []screenResponse
	if err := json.Unmarshal(respBody, &results); err != nil {
		return nil, false, fmt.Errorf("decode TRM sanctions response: %w", err)
	}

	// Only addresses present in the response are recorded. Callers must treat
	// a missing address as an error (fail closed), not as "not sanctioned".
	out := make(map[string]bool, len(results))
	for _, item := range results {
		out[normalizeAddress(item.Address)] = item.IsSanctioned
	}
	return out, false, nil
}

func (o *OFAC) setRateLimitCooldown(resp *http.Response, body []byte) {
	cooldown := rateLimitCooldown(resp, body)
	until := o.now().Add(cooldown)
	o.mu.Lock()
	if until.After(o.cooldownUntil) {
		o.cooldownUntil = until
	}
	loggedUntil := o.cooldownUntil
	st := o.store
	o.mu.Unlock()
	log.WithFields(log.Fields{
		"cooldown": cooldown.String(),
		"until":    loggedUntil.UTC().Format(time.RFC3339),
	}).Warn("TRM sanctions API rate-limited; pausing further OFAC requests")
	if st != nil {
		if err := st.setCooldownUntil(loggedUntil); err != nil {
			log.WithError(err).Warn("OFAC persistent cooldown write failed")
		}
	}
}

func rateLimitCooldown(resp *http.Response, body []byte) time.Duration {
	if resp != nil {
		if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil && secs > 0 {
				return clampCooldown(time.Duration(secs) * time.Second)
			}
		}
	}
	if d, ok := parseWaitDuration(body); ok {
		return clampCooldown(d)
	}
	return defaultRateLimitCooldown
}

// parseWaitDuration reads TRM's "Wait 86400 second(s)" from the error body.
func parseWaitDuration(body []byte) (time.Duration, bool) {
	const marker = "Wait "
	s := string(body)
	i := strings.Index(s, marker)
	if i < 0 {
		return 0, false
	}
	rest := s[i+len(marker):]
	j := 0
	for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
		j++
	}
	if j == 0 {
		return 0, false
	}
	secs, err := strconv.Atoi(rest[:j])
	if err != nil || secs <= 0 {
		return 0, false
	}
	return time.Duration(secs) * time.Second, true
}

func clampCooldown(d time.Duration) time.Duration {
	if d < defaultRateLimitCooldown {
		return defaultRateLimitCooldown
	}
	if d > maxRateLimitCooldown {
		return maxRateLimitCooldown
	}
	return d
}

func normalizeAddress(address string) string {
	if strings.HasPrefix(address, "0x") || strings.HasPrefix(address, "0X") {
		return strings.ToLower(address)
	}
	return address
}

func truncateForLog(body []byte) string {
	const max = 180
	s := string(body)
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
