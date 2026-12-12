package store

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const fakeKVPathPrefix = "/accounts/acc/storage/kv/namespaces/ns/values/"

type fakeKV struct {
	srv *httptest.Server

	mu              sync.Mutex
	values          map[string][]byte // escaped key -> raw value
	gets            int
	puts            int
	failGet         bool
	failPut         bool
	lastAuth        string
	lastEscapedPath string
}

func newFakeKV(t *testing.T) *fakeKV {
	t.Helper()
	f := &fakeKV{values: make(map[string][]byte)}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeKV) handle(w http.ResponseWriter, r *http.Request) {
	escaped := r.URL.EscapedPath()
	escapedKey, ok := strings.CutPrefix(escaped, fakeKVPathPrefix)
	logical, unescapeErr := url.PathUnescape(escapedKey)

	f.mu.Lock()
	f.lastAuth = r.Header.Get("Authorization")
	f.lastEscapedPath = escaped
	if !ok || escapedKey == "" || unescapeErr != nil {
		f.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	key := logical
	switch r.Method {
	case http.MethodGet:
		if f.failGet {
			f.mu.Unlock()
			http.Error(w, `{"success":false,"errors":[{"message":"kv boom"}]}`, http.StatusInternalServerError)
			return
		}
		f.gets++
		data, exists := f.values[key]
		f.mu.Unlock()
		if !exists {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	case http.MethodPut:
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if f.failPut {
			f.mu.Unlock()
			http.Error(w, "kv put boom", http.StatusInternalServerError)
			return
		}
		f.puts++
		f.values[key] = body
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"success":true}`))
	default:
		f.mu.Unlock()
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (f *fakeKV) snapshot() (gets, puts int, auth, path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets, f.puts, f.lastAuth, f.lastEscapedPath
}

func (f *fakeKV) value(key string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.values[key]
	return append([]byte(nil), data...), ok
}

func (f *fakeKV) setFail(get, put bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failGet = get
	f.failPut = put
}

func testKVConfig(f *fakeKV, key string, debounce time.Duration) *KVConfig {
	return &KVConfig{
		AccountID:   "acc",
		NamespaceID: "ns",
		APIToken:    "tok",
		BaseURL:     f.srv.URL,
		Key:         key,
		Debounce:    debounce,
		HTTPClient:  &http.Client{Timeout: 5 * time.Second},
	}
}

func openWithKV(t *testing.T, dir string, cfg *KVConfig) *Store {
	t.Helper()
	st, err := OpenWithOptions(Options{DataDir: dir, KV: cfg})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestKVConfigFromEnv(t *testing.T) {
	t.Setenv("CF_ACCOUNT_ID", " acc ")
	t.Setenv("CF_KV_NAMESPACE_ID", "ns")
	t.Setenv("CF_KV_API_TOKEN", "tok")
	t.Setenv("CF_KV_BASE_URL", "")
	t.Setenv("CF_KV_KEY", "")
	t.Setenv("CF_KV_DEBOUNCE_MS", "")

	cfg := KVConfigFromEnv()
	if cfg == nil {
		t.Fatal("expected config when all three CF_* variables are present")
	}
	norm := cfg.normalized()
	if norm.BaseURL != defaultKVBaseURL {
		t.Fatalf("base url = %q", norm.BaseURL)
	}
	if norm.Key != DefaultKVKey {
		t.Fatalf("key = %q", norm.Key)
	}
	if norm.Debounce != defaultKVDebounce {
		t.Fatalf("debounce = %v", norm.Debounce)
	}

	t.Setenv("CF_KV_BASE_URL", "https://example.test/client/v4/")
	t.Setenv("CF_KV_KEY", "custom/state.json")
	t.Setenv("CF_KV_DEBOUNCE_MS", "250")
	norm = KVConfigFromEnv().normalized()
	if norm.BaseURL != "https://example.test/client/v4" {
		t.Fatalf("base url = %q", norm.BaseURL)
	}
	if norm.Key != "custom/state.json" {
		t.Fatalf("key = %q", norm.Key)
	}
	if norm.Debounce != minKVDebounce {
		t.Fatalf("debounce = %v, want the %v floor", norm.Debounce, minKVDebounce)
	}

	t.Setenv("CF_KV_DEBOUNCE_MS", "900000")
	if got := KVConfigFromEnv().normalized().Debounce; got != maxKVDebounce {
		t.Fatalf("debounce = %v, want the %v ceiling", got, maxKVDebounce)
	}

	t.Setenv("CF_KV_API_TOKEN", "")
	if KVConfigFromEnv() != nil {
		t.Fatal("expected nil config when the API token is missing")
	}
}

func TestStorageStatusLocalMode(t *testing.T) {
	st, err := Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got := st.StorageStatus().Mode; got != "local" {
		t.Fatalf("mode = %q", got)
	}
}

func TestKVMigratesLocalStateToEmptyNamespace(t *testing.T) {
	dir := t.TempDir()
	local, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	rec, plain, err := local.CreateAPIKey("迁移密钥")
	if err != nil {
		t.Fatal(err)
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}

	fake := newFakeKV(t)
	st := openWithKV(t, dir, testKVConfig(fake, DefaultKVKey, time.Minute))

	keys := st.ListAPIKeys()
	if len(keys) != 1 || keys[0].ID != rec.ID {
		t.Fatalf("local key not preserved through migration: %+v", keys)
	}
	data, ok := fake.value(DefaultKVKey)
	if !ok {
		t.Fatal("expected the empty namespace to be seeded from local state")
	}
	var remote PersistedState
	if err := json.Unmarshal(data, &remote); err != nil {
		t.Fatalf("seeded KV value is not valid JSON: %v", err)
	}
	if _, ok := remote.APIKeys[rec.ID]; !ok {
		t.Fatalf("seeded KV value missing key %s", rec.ID)
	}
	if got := remote.APIKeys[rec.ID].Secret; got != plain {
		t.Fatal("seeded KV value must keep the API key secret for admin re-copy")
	}
	gets, _, auth, path := fake.snapshot()
	if gets != 1 {
		t.Fatalf("gets = %d", gets)
	}
	if auth != "Bearer tok" {
		t.Fatalf("authorization header = %q", auth)
	}
	if path != fakeKVPathPrefix+"robin2api%2Fstate.json" {
		t.Fatalf("escaped path = %q", path)
	}
}

func TestKVRemoteStateWinsOverLocal(t *testing.T) {
	dir := t.TempDir()
	local, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := local.CreateAPIKey("本地密钥"); err != nil {
		t.Fatal(err)
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}

	remote := PersistedState{
		Version:  1,
		Settings: DefaultSettings(),
		Accounts: map[string]*AccountRecord{},
		APIKeys: map[string]*APIKeyRecord{
			"key_remote": {ID: "key_remote", Name: "远端密钥", Prefix: "vk-remote...", Hash: "deadbeef"},
		},
	}
	raw, err := json.Marshal(&remote)
	if err != nil {
		t.Fatal(err)
	}
	fake := newFakeKV(t)
	fake.mu.Lock()
	fake.values[DefaultKVKey] = raw
	fake.mu.Unlock()

	st := openWithKV(t, dir, testKVConfig(fake, DefaultKVKey, time.Minute))
	keys := st.ListAPIKeys()
	if len(keys) != 1 || keys[0].ID != "key_remote" {
		t.Fatalf("remote state did not win: %+v", keys)
	}

	localRaw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mirrored PersistedState
	if err := json.Unmarshal(localRaw, &mirrored); err != nil {
		t.Fatal(err)
	}
	if _, ok := mirrored.APIKeys["key_remote"]; !ok {
		t.Fatal("remote state was not mirrored to the local state file")
	}
}

func TestKVReadFailureKeepsLocalStateAndDisablesWrites(t *testing.T) {
	dir := t.TempDir()
	local, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = local.CreateAPIKey("离线密钥"); err != nil {
		t.Fatal(err)
	}
	if err := local.Close(); err != nil {
		t.Fatal(err)
	}

	fake := newFakeKV(t)
	fake.setFail(true, false)
	st := openWithKV(t, dir, testKVConfig(fake, DefaultKVKey, time.Minute))

	if got := len(st.ListAPIKeys()); got != 1 {
		t.Fatalf("local keys after failed KV read = %d", got)
	}
	status := st.StorageStatus()
	if status.Mode != "cloudflare-kv" || status.Writable {
		t.Fatalf("status = %+v, want KV mode with writes disabled", status)
	}
	if !strings.Contains(status.LastError, "500") {
		t.Fatalf("last error = %q", status.LastError)
	}

	if _, _, err := st.CreateAPIKey("降级后新增"); err != nil {
		t.Fatal(err)
	}
	_, puts, _, _ := fake.snapshot()
	if puts != 0 {
		t.Fatalf("KV must not be written after a failed initial read, puts = %d", puts)
	}
	if got := len(st.ListAPIKeys()); got != 2 {
		t.Fatalf("local writes should still work, keys = %d", got)
	}
}

func TestKVFlushesOnClose(t *testing.T) {
	fake := newFakeKV(t)
	dir := t.TempDir()
	// A long debounce proves Close performs the flush instead of the timer.
	st, err := OpenWithOptions(Options{DataDir: dir, KV: testKVConfig(fake, DefaultKVKey, time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	rec, _, err := st.CreateAPIKey("关闭前写入")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	data, ok := fake.value(DefaultKVKey)
	if !ok {
		t.Fatal("expected a snapshot flushed on Close")
	}
	var remote PersistedState
	if err := json.Unmarshal(data, &remote); err != nil {
		t.Fatal(err)
	}
	if _, ok := remote.APIKeys[rec.ID]; !ok {
		t.Fatal("flushed snapshot missing the API key created before Close")
	}
	// Close is idempotent.
	if err := st.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestKVWriteFailureSurfacesOnClose(t *testing.T) {
	fake := newFakeKV(t)
	fake.setFail(false, true)
	st, err := OpenWithOptions(Options{DataDir: t.TempDir(), KV: testKVConfig(fake, DefaultKVKey, time.Minute)})
	if err != nil {
		t.Fatalf("OpenWithOptions should tolerate a failing KV: %v", err)
	}
	if _, _, err := st.CreateAPIKey("写入失败"); err != nil {
		t.Fatal(err)
	}
	err = st.Close()
	if err == nil {
		t.Fatal("expected Close to report the failed final flush")
	}
	if !strings.Contains(err.Error(), "KV") {
		t.Fatalf("error = %v", err)
	}
}

func TestKVKeyEscaping(t *testing.T) {
	fake := newFakeKV(t)
	st := openWithKV(t, t.TempDir(), testKVConfig(fake, "dirs/my state.json", time.Minute))
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, _, path := fake.snapshot()
	want := fakeKVPathPrefix + "dirs%2Fmy%20state.json"
	if path != want {
		t.Fatalf("escaped path = %q, want %q", path, want)
	}
}
