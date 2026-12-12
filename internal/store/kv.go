package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Cloudflare KV persistence is optional and opt-in through environment
// variables. It exists for hosts whose local disk is wiped on every redeploy
// or wake-up (Render free tier, Fly Machines, Cloud Run, etc.): the local
// state.json stays as a write-through mirror while the KV namespace becomes
// the durable source of truth.
//
// Design notes:
//   - Startup reads KV first; a non-empty KV record replaces the local state
//     and is mirrored back to disk. An empty namespace is seeded from the
//     local state (migration), so enabling KV on a running deployment does
//     not lose accounts.
//   - If the KV record exists but cannot be read or decoded, the store keeps
//     the local state and stays in read-only/KV-write-disabled mode. A
//     transient network error must never let an empty local state clobber a
//     live deployment.
//   - Writes are coalesced (latest snapshot wins) and pushed after a debounce
//     window (default 60s, CF_KV_DEBOUNCE_MS) to stay near the free-tier write
//     quota of 1000 writes/day. Close() flushes the pending snapshot so a
//     graceful shutdown does not lose the last change.

const (
	// DefaultKVKey is the key used inside the Cloudflare KV namespace.
	DefaultKVKey = "robin2api/state.json"

	defaultKVBaseURL  = "https://api.cloudflare.com/client/v4"
	defaultKVTimeout  = 15 * time.Second
	defaultKVDebounce = 60 * time.Second
	minKVDebounce     = 1 * time.Second
	maxKVDebounce     = 10 * time.Minute
	kvMaxBody         = 32 << 20
	kvRetryBaseDelay  = 30 * time.Second
	kvRetryMaxDelay   = 5 * time.Minute
)

// KVConfig describes how to reach one Cloudflare KV namespace.
type KVConfig struct {
	AccountID   string
	NamespaceID string
	APIToken    string
	BaseURL     string
	Key         string
	Debounce    time.Duration
	Timeout     time.Duration

	// HTTPClient is only overridden by tests; production uses a timeout-bound
	// default client.
	HTTPClient *http.Client
}

// KVConfigFromEnv builds a KVConfig from the same environment variable names
// used by the sibling webg-gateway project, so an existing Cloudflare API
// token and namespace can be reused. All three of CF_ACCOUNT_ID,
// CF_KV_NAMESPACE_ID and CF_KV_API_TOKEN are required; otherwise nil is
// returned and the gateway stays on local files.
func KVConfigFromEnv() *KVConfig {
	accountID := strings.TrimSpace(os.Getenv("CF_ACCOUNT_ID"))
	namespaceID := strings.TrimSpace(os.Getenv("CF_KV_NAMESPACE_ID"))
	apiToken := strings.TrimSpace(os.Getenv("CF_KV_API_TOKEN"))
	if accountID == "" || namespaceID == "" || apiToken == "" {
		return nil
	}
	cfg := &KVConfig{
		AccountID:   accountID,
		NamespaceID: namespaceID,
		APIToken:    apiToken,
	}
	if v := strings.TrimSpace(os.Getenv("CF_KV_BASE_URL")); v != "" {
		cfg.BaseURL = v
	}
	if v := strings.TrimSpace(os.Getenv("CF_KV_KEY")); v != "" {
		cfg.Key = v
	}
	if v := strings.TrimSpace(os.Getenv("CF_KV_DEBOUNCE_MS")); v != "" {
		if ms, err := strconv.Atoi(v); err == nil && ms > 0 {
			cfg.Debounce = time.Duration(ms) * time.Millisecond
		}
	}
	return cfg
}

func (c *KVConfig) normalized() *KVConfig {
	cp := *c
	cp.AccountID = strings.TrimSpace(cp.AccountID)
	cp.NamespaceID = strings.TrimSpace(cp.NamespaceID)
	cp.APIToken = strings.TrimSpace(cp.APIToken)
	if cp.BaseURL == "" {
		cp.BaseURL = defaultKVBaseURL
	}
	cp.BaseURL = strings.TrimRight(strings.TrimSpace(cp.BaseURL), "/")
	if cp.Key == "" {
		cp.Key = DefaultKVKey
	}
	if cp.Debounce <= 0 {
		cp.Debounce = defaultKVDebounce
	}
	if cp.Debounce < minKVDebounce {
		cp.Debounce = minKVDebounce
	}
	if cp.Debounce > maxKVDebounce {
		cp.Debounce = maxKVDebounce
	}
	if cp.Timeout <= 0 {
		cp.Timeout = defaultKVTimeout
	}
	return &cp
}

// kvClient is a minimal Cloudflare KV REST client (GET / PUT on a single key).
type kvClient struct {
	cfg  *KVConfig
	http *http.Client
}

func newKVClient(cfg *KVConfig) *kvClient {
	normalized := cfg.normalized()
	client := normalized.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: normalized.Timeout}
	}
	return &kvClient{cfg: normalized, http: client}
}

func (c *kvClient) endpoint() string {
	return fmt.Sprintf("%s/accounts/%s/storage/kv/namespaces/%s/values/%s",
		c.cfg.BaseURL,
		url.PathEscape(c.cfg.AccountID),
		url.PathEscape(c.cfg.NamespaceID),
		url.PathEscape(c.cfg.Key))
}

func (c *kvClient) request(ctx context.Context, method string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIToken)
	req.Header.Set("User-Agent", "robin2api-kv/1")
	if body != nil {
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	}
	return req, nil
}

// get returns the raw value and whether the key exists. A missing key is not
// an error (Cloudflare answers 404 for it).
func (c *kvClient) get(ctx context.Context) ([]byte, bool, error) {
	req, err := c.request(ctx, http.MethodGet, nil)
	if err != nil {
		return nil, false, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("kv get %q: %w", c.cfg.Key, err)
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, kvMaxBody))
	if resp.StatusCode == http.StatusNotFound {
		return nil, false, nil
	}
	if readErr != nil {
		return nil, false, fmt.Errorf("kv get %q: read body: %w", c.cfg.Key, readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false, fmt.Errorf("kv get %q: HTTP %d: %s", c.cfg.Key, resp.StatusCode, bodySnippet(body))
	}
	return body, true, nil
}

func (c *kvClient) put(ctx context.Context, data []byte) error {
	req, err := c.request(ctx, http.MethodPut, strings.NewReader(string(data)))
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("kv put %q: %w", c.cfg.Key, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("kv put %q: HTTP %d: %s", c.cfg.Key, resp.StatusCode, bodySnippet(body))
	}
	return nil
}

func bodySnippet(body []byte) string {
	s := strings.TrimSpace(string(body))
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// kvSync serializes background KV writes: every schedule() call replaces the
// pending snapshot, and a single goroutine pushes the latest one after the
// debounce window. Failed pushes are retried with exponential backoff.
type kvSync struct {
	client   *kvClient
	debounce time.Duration

	wake chan struct{}
	stop chan struct{}
	done chan struct{}

	mu         sync.Mutex
	pending    []byte
	hasPending bool
	syncedAt   time.Time
	lastErr    string
	stopped    bool
	retryDelay time.Duration
}

func newKVSync(client *kvClient) *kvSync {
	k := &kvSync{
		client:   client,
		debounce: client.cfg.Debounce,
		wake:     make(chan struct{}, 1),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	go k.run()
	return k
}

func (k *kvSync) schedule(data []byte) {
	k.mu.Lock()
	if k.stopped {
		k.mu.Unlock()
		return
	}
	k.pending = append([]byte(nil), data...)
	k.hasPending = true
	k.mu.Unlock()

	select {
	case k.wake <- struct{}{}:
	default:
	}
}

func (k *kvSync) run() {
	defer close(k.done)
	for {
		select {
		case <-k.stop:
			k.flushWithTimeout(5*time.Second, 1)
			return
		case <-k.wake:
			if !k.waitDebounce() {
				k.flushWithTimeout(5*time.Second, 1)
				return
			}
			k.flush(context.Background(), 3)
		}
	}
}

// waitDebounce coalesces bursts of schedule() calls and reports false when the
// syncer is shutting down. The timer is armed when the burst starts and is not
// extended by later snapshots, so a steady stream of per-request saves still
// produces at most one KV write per debounce window.
func (k *kvSync) waitDebounce() bool {
	timer := time.NewTimer(k.debounce)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return true
		case <-k.stop:
			return false
		case <-k.wake:
			// Drain the newest snapshot; the armed timer bounds the delay.
		}
	}
}

func (k *kvSync) flushWithTimeout(timeout time.Duration, attempts int) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	k.flush(ctx, attempts)
}

func (k *kvSync) flush(ctx context.Context, attempts int) {
	k.mu.Lock()
	if !k.hasPending {
		k.mu.Unlock()
		return
	}
	data := k.pending
	k.pending = nil
	k.hasPending = false
	k.mu.Unlock()

	var putErr error
flushLoop:
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			case <-ctx.Done():
				putErr = ctx.Err()
				break flushLoop
			}
		}
		putErr = k.client.put(ctx, data)
		if putErr == nil {
			break
		}
	}

	k.mu.Lock()
	if putErr == nil {
		k.syncedAt = time.Now()
		k.lastErr = ""
		k.retryDelay = 0
	} else {
		k.lastErr = putErr.Error()
		// Keep the snapshot for a later retry, but never overwrite a newer one.
		if !k.hasPending {
			k.pending = data
			k.hasPending = true
		}
	}
	stopped := k.stopped
	delay := k.retryDelay
	if putErr != nil {
		if delay <= 0 {
			delay = kvRetryBaseDelay
		} else {
			delay *= 2
		}
		if delay > kvRetryMaxDelay {
			delay = kvRetryMaxDelay
		}
		k.retryDelay = delay
	}
	k.mu.Unlock()

	if putErr == nil {
		return
	}
	log.Printf("store: Cloudflare KV write failed: %v (retrying in %s)", putErr, delay)
	if !stopped {
		k.retryAfter(delay)
	}
}

func (k *kvSync) retryAfter(delay time.Duration) {
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			k.mu.Lock()
			pending := k.hasPending
			stopped := k.stopped
			k.mu.Unlock()
			if pending && !stopped {
				select {
				case k.wake <- struct{}{}:
				default:
				}
			}
		case <-k.stop:
		}
	}()
}

func (k *kvSync) snapshot() (time.Time, string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.syncedAt, k.lastErr
}

func (k *kvSync) close(timeout time.Duration) error {
	k.mu.Lock()
	if k.stopped {
		k.mu.Unlock()
		select {
		case <-k.done:
		case <-time.After(timeout):
			return errors.New("store: timeout waiting for KV sync shutdown")
		}
		return nil
	}
	k.stopped = true
	close(k.stop)
	k.mu.Unlock()

	select {
	case <-k.done:
	case <-time.After(timeout):
		return errors.New("store: timeout waiting for KV sync shutdown")
	}

	k.mu.Lock()
	lastErr := k.lastErr
	k.mu.Unlock()
	if lastErr != "" {
		return fmt.Errorf("store: final Cloudflare KV flush failed: %s", lastErr)
	}
	return nil
}

// initKV loads the remote snapshot (or seeds an empty namespace) and starts the
// write-through syncer. It is called during Open, before the store is shared.
func (s *Store) initKV(cfg *KVConfig) error {
	client := newKVClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), client.cfg.Timeout)
	defer cancel()

	raw, found, err := client.get(ctx)
	if err != nil {
		return err
	}
	if found {
		var remote PersistedState
		if err := json.Unmarshal(raw, &remote); err != nil {
			return fmt.Errorf("decode remote state (%d bytes): %w", len(raw), err)
		}
		normalizeState(&remote)
		s.state = remote
		if err := s.saveLocalLocked(); err != nil {
			log.Printf("store: Cloudflare KV state loaded but local mirror failed: %v", err)
		}
		log.Printf("store: loaded state from Cloudflare KV key %q (%d account(s), %d API key(s))", client.cfg.Key, len(remote.Accounts), len(remote.APIKeys))
	} else {
		data, err := json.MarshalIndent(&s.state, "", "  ")
		if err != nil {
			return fmt.Errorf("encode local state for KV migration: %w", err)
		}
		if err := client.put(ctx, data); err != nil {
			log.Printf("store: Cloudflare KV key %q is empty and seeding it failed: %v", client.cfg.Key, err)
		} else {
			log.Printf("store: seeded empty Cloudflare KV key %q from local state", client.cfg.Key)
		}
	}

	s.kvCfg = client.cfg
	s.kvWritable = true
	s.kv = newKVSync(client)
	return nil
}

// StorageStatus is a secret-free description of where state is persisted.
type StorageStatus struct {
	Mode       string `json:"mode"` // local | cloudflare-kv
	Key        string `json:"key,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
	Writable   bool   `json:"writable"`
	LastSyncAt string `json:"last_sync_at,omitempty"`
	LastError  string `json:"last_error,omitempty"`
}

// StorageStatus reports the active persistence backend for the admin UI and
// the status command.
func (s *Store) StorageStatus() StorageStatus {
	s.mu.RLock()
	kv := s.kv
	cfg := s.kvCfg
	writable := s.kvWritable
	initErr := s.kvInitErr
	s.mu.RUnlock()

	if cfg == nil {
		return StorageStatus{Mode: "local"}
	}
	status := StorageStatus{
		Mode:      "cloudflare-kv",
		Key:       cfg.Key,
		Namespace: maskNamespace(cfg.NamespaceID),
		Writable:  writable,
		LastError: initErr,
	}
	if kv != nil {
		syncedAt, lastErr := kv.snapshot()
		if !syncedAt.IsZero() {
			status.LastSyncAt = syncedAt.Format(time.RFC3339)
		}
		if lastErr != "" {
			status.LastError = lastErr
		}
	}
	return status
}

func maskNamespace(ns string) string {
	if len(ns) <= 8 {
		return ns
	}
	return ns[:8] + "…"
}
