package gateway

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilk/robin2api/internal/engine"
	"github.com/vilk/robin2api/internal/oauth"
	"github.com/vilk/robin2api/internal/proxy"
	"github.com/vilk/robin2api/internal/store"
	"github.com/vilk/robin2api/internal/wire"
)

func buildTestRobinFrameMode(convID, text string, mode uint64) []byte {
	attr := "Gemini Neon"
	switch mode {
	case 1:
		attr = "Gemini Helium"
	case 8:
		attr = "Gemini Carbon"
	case 6:
		attr = "Gemini Flash Lite"
	}
	modelResp := wire.Concat(
		wire.FieldString(1, "resp-1"),
		wire.FieldBytes(2, wire.FieldString(1, text)),
	)
	clientResp := wire.Concat(
		wire.FieldBytes(1, modelResp),
		wire.FieldBytes(2, wire.Concat(wire.FieldString(1, convID), wire.FieldString(2, "req-1"))),
		wire.FieldVarint(9, 1),
		wire.FieldString(30, attr),
		wire.FieldVarint(41, mode),
		wire.FieldVarint(42, 2),
	)
	outer := wire.FieldBytes(1003, wire.FieldBytes(1, clientResp))
	framed, _ := wire.FrameGRPC(outer)
	return framed
}

type gatewayStreamEnv struct {
	server *httptest.Server
	store  *store.Store
	key    string
	mu     sync.Mutex
	bodies [][]byte
}

func newGatewayStreamEnv(t *testing.T) *gatewayStreamEnv {
	t.Helper()
	env := &gatewayStreamEnv{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != wire.RPCProcessQuery {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		env.mu.Lock()
		env.bodies = append(env.bodies, append([]byte(nil), body...))
		env.mu.Unlock()
		mode := uint64(3)
		if fields, err := parseTurnTemplate(body); err == nil {
			if f, err := wire.FindOne(fields, 47, wire.WireVarint); err == nil && f != nil {
				if v, err := wire.ScalarUint64(f); err == nil {
					mode = v
				}
			}
		}
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Grpc-Status", "0")
		_, _ = w.Write(buildTestRobinFrameMode("conv-stream-test", "OK", mode))
	}))
	t.Cleanup(upstream.Close)

	st, err := store.Open(t.TempDir(), "test-pass-123")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if _, err := st.UpsertAccount(&store.AccountRecord{
		Email: "ultra@example.test", Subject: "sub_ultra_stream", Enabled: true,
		AccessToken: "valid-token", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
		Subscription: oauth.SubscriptionInfo{Source: "official", RPC: "GetUserStatus", Status: "ok", Tier: "ultra"},
	}); err != nil {
		t.Fatalf("UpsertAccount: %v", err)
	}
	_, secret, err := st.CreateAPIKey("stream-test")
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	env.store = st
	env.key = secret

	eng := engine.New(st, proxy.NewDialer(""))
	eng.HTTPClient = upstream.Client()
	eng.RobinOrigin = upstream.URL
	srv := NewServer(eng)
	env.server = httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		env.server.Close()
		srv.CloseFlows()
	})
	return env
}

func (e *gatewayStreamEnv) post(t *testing.T, path, payload string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.server.URL+path, strings.NewReader(payload))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+e.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

func (e *gatewayStreamEnv) lastBody(t *testing.T) []byte {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.bodies) == 0 {
		t.Fatal("upstream received no request body")
	}
	return e.bodies[len(e.bodies)-1]
}

func parseTurnTemplate(body []byte) ([]wire.RawField, error) {
	dec := wire.NewStreamFrameDecoder(wire.MaxMessageBytes)
	frames, err := dec.Feed(body)
	if err != nil || len(frames) != 3 {
		return nil, fmt.Errorf("turn wire frames=%d err=%v", len(frames), err)
	}
	outer, err := wire.Parse(frames[0])
	if err != nil {
		return nil, fmt.Errorf("parse outer: %w", err)
	}
	envelope, err := wire.FindOne(outer, 1000, wire.WireBytes)
	if err != nil || envelope == nil {
		return nil, fmt.Errorf("field 1000 missing: %w", err)
	}
	init, err := wire.Parse(envelope.Payload)
	if err != nil {
		return nil, fmt.Errorf("parse init: %w", err)
	}
	request, err := wire.FindOne(init, 1001, wire.WireBytes)
	if err != nil || request == nil {
		return nil, fmt.Errorf("field 1001 missing: %w", err)
	}
	wrapped, err := wire.Parse(request.Payload)
	if err != nil {
		return nil, fmt.Errorf("parse wrapped: %w", err)
	}
	template, err := wire.FindOne(wrapped, 1, wire.WireBytes)
	if err != nil || template == nil {
		return nil, fmt.Errorf("template missing: %w", err)
	}
	fields, err := wire.Parse(template.Payload)
	if err != nil {
		return nil, fmt.Errorf("parse template: %w", err)
	}
	return fields, nil
}

func decodeTurnFields(t *testing.T, body []byte) (thinking, mode uint64) {
	t.Helper()
	fields, err := parseTurnTemplate(body)
	if err != nil {
		t.Fatal(err)
	}
	think, err := wire.FindOne(fields, 48, wire.WireVarint)
	if err != nil || think == nil {
		t.Fatalf("thinking field 48 missing: %v", err)
	}
	thinking, err = wire.ScalarUint64(think)
	if err != nil {
		t.Fatalf("decode thinking: %v", err)
	}
	modeField, err := wire.FindOne(fields, 47, wire.WireVarint)
	if err != nil || modeField == nil {
		t.Fatalf("mode field 47 missing: %v", err)
	}
	mode, err = wire.ScalarUint64(modeField)
	if err != nil {
		t.Fatalf("decode mode: %v", err)
	}
	if tempField, err := wire.FindOne(fields, 31, wire.WireVarint); err != nil {
		t.Fatalf("find temporary chat field 31: %v", err)
	} else if tempField != nil {
		t.Fatal("normal turn must omit field 31 (TemporaryChat), otherwise upstream forces mode 6")
	}
	return thinking, mode
}

func TestGatewayModelSuffixReachesUpstreamThinkingField(t *testing.T) {
	env := newGatewayStreamEnv(t)
	for _, tc := range []struct {
		model     string
		wantModel string
		wantLevel uint64
		wantMode  uint64
	}{
		{model: "gemini-helium-low", wantModel: "gemini-helium-low", wantLevel: 0, wantMode: 1},
		{model: "gemini-helium-medium", wantModel: "gemini-helium-medium", wantLevel: 1, wantMode: 1},
		{model: "gemini-helium-high", wantModel: "gemini-helium-high", wantLevel: 2, wantMode: 1},
		{model: "gemini-hydrogen-high", wantModel: "gemini-helium-high", wantLevel: 2, wantMode: 1},
		{model: "gemini-neon-low", wantModel: "gemini-neon-low", wantLevel: 0, wantMode: 3},
		{model: "gemini-neon-high", wantModel: "gemini-neon-high", wantLevel: 2, wantMode: 3},
		{model: "gemini-carbon-high", wantModel: "gemini-carbon-high", wantLevel: 2, wantMode: 8},
	} {
		resp := env.post(t, "/v1/chat/completions", `{"model":"`+tc.model+`","messages":[{"role":"user","content":"hi"}]}`)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", tc.model, resp.StatusCode, body)
		}
		if !strings.Contains(string(body), `"model":"`+tc.wantModel+`"`) {
			t.Fatalf("%s response model=%s, want %s; body=%s", tc.model, string(body), tc.wantModel, body)
		}
		gotLevel, gotMode := decodeTurnFields(t, env.lastBody(t))
		if gotLevel != tc.wantLevel || gotMode != tc.wantMode {
			t.Fatalf("%s wire thinking=%d mode=%d, want thinking=%d mode=%d", tc.model, gotLevel, gotMode, tc.wantLevel, tc.wantMode)
		}
	}
}

func TestGatewayStreamModeOverridesClientFlag(t *testing.T) {
	env := newGatewayStreamEnv(t)
	if _, err := env.store.UpdateSettings(func(s *store.Settings) error {
		s.StreamMode = store.StreamModeNonStream
		return nil
	}); err != nil {
		t.Fatalf("set non_stream: %v", err)
	}
	resp := env.post(t, "/v1/chat/completions", `{"model":"gemini-neon-high","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("non_stream status=%d body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("non_stream content-type=%q, want JSON", ct)
	}
	if strings.Contains(string(body), "data:") {
		t.Fatalf("non_stream response unexpectedly contained SSE: %s", body)
	}

	if _, err := env.store.UpdateSettings(func(s *store.Settings) error {
		s.StreamMode = store.StreamModeStream
		return nil
	}); err != nil {
		t.Fatalf("set stream: %v", err)
	}
	resp = env.post(t, "/v1/chat/completions", `{"model":"gemini-neon-high","messages":[{"role":"user","content":"hi"}]}`)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status=%d body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("stream content-type=%q, want SSE", ct)
	}
	if !strings.Contains(string(body), "data: ") || !strings.Contains(string(body), "[DONE]") {
		t.Fatalf("stream response missing SSE frames: %s", body)
	}
}

func TestGatewayStreamModeAppliesToAnthropicAndResponses(t *testing.T) {
	env := newGatewayStreamEnv(t)
	if _, err := env.store.UpdateSettings(func(s *store.Settings) error {
		s.StreamMode = store.StreamModeNonStream
		return nil
	}); err != nil {
		t.Fatalf("set non_stream: %v", err)
	}
	cases := []struct {
		path string
		body string
		want string
	}{
		{path: "/v1/messages", body: `{"model":"gemini-neon-high","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`, want: `"type":"message"`},
		{path: "/v1/responses", body: `{"model":"gemini-neon-high","stream":true,"input":"hi"}`, want: `"object":"response"`},
	}
	for _, tc := range cases {
		resp := env.post(t, tc.path, tc.body)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), tc.want) {
			t.Fatalf("%s non_stream status=%d body=%s", tc.path, resp.StatusCode, body)
		}
		if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
			t.Fatalf("%s returned SSE despite non_stream mode", tc.path)
		}
	}

	if _, err := env.store.UpdateSettings(func(s *store.Settings) error {
		s.StreamMode = store.StreamModeStream
		return nil
	}); err != nil {
		t.Fatalf("set stream: %v", err)
	}
	for _, tc := range cases {
		resp := env.post(t, tc.path, tc.body)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s stream status=%d body=%s", tc.path, resp.StatusCode, body)
		}
		if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") || !strings.Contains(string(body), "event:") {
			t.Fatalf("%s did not return SSE: type=%q body=%s", tc.path, resp.Header.Get("Content-Type"), body)
		}
	}
}
