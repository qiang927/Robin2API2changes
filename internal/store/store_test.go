package store

import (
	"testing"
)

func TestStoreLifecycleAndPersistence(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, "secret-admin-pass")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	if !s.VerifyAdminPassword("secret-admin-pass") {
		t.Fatal("VerifyAdminPassword failed for correct password")
	}
	if s.VerifyAdminPassword("wrong-pass") {
		t.Fatal("VerifyAdminPassword accepted wrong password")
	}

	keyRec, plain, err := s.CreateAPIKey("")
	if err != nil || keyRec.ID == "" || plain == "" {
		t.Fatalf("CreateAPIKey failed: %v", err)
	}
	if len(plain) < 4 || plain[:3] != "vk-" {
		t.Fatalf("expected vk- prefix, got %q", plain)
	}
	if keyRec.Name != "默认密钥" {
		t.Fatalf("expected default Chinese name 默认密钥, got %q", keyRec.Name)
	}
	if len(keyRec.CreatedAt) != 19 || keyRec.CreatedAt[10] != ' ' {
		t.Fatalf("expected local YYYY-MM-DD HH:mm:ss timestamp, got %q", keyRec.CreatedAt)
	}
	authed, ok := s.AuthenticateAPIKey(plain)
	if !ok || authed.ID != keyRec.ID {
		t.Fatalf("AuthenticateAPIKey failed: ok=%v, rec=%+v", ok, authed)
	}

	acc, err := s.UpsertAccount(&AccountRecord{
		Email:        "demo@example.com",
		Subject:      "sub_12345",
		Label:        "Demo Account",
		Enabled:      true,
		AccessToken:  "at_1",
		RefreshToken: "rt_1",
	})
	if err != nil || acc.ID == "" {
		t.Fatalf("UpsertAccount failed: %v", err)
	}

	// Re-open from disk and ensure persistence
	s2, err := Open(dir, "")
	if err != nil {
		t.Fatalf("Re-open failed: %v", err)
	}
	if _, ok := s2.AuthenticateAPIKey(plain); !ok {
		t.Fatal("API key did not persist across reload")
	}
	listed := s2.ListAPIKeys()
	if len(listed) != 1 || listed[0].Secret != plain {
		t.Fatalf("expected persisted key secret for local admin re-copy, got %+v", listed)
	}
	if err := s2.RevokeAPIKey(keyRec.ID); err != nil {
		t.Fatalf("RevokeAPIKey failed: %v", err)
	}
	if _, ok := s2.AuthenticateAPIKey(plain); ok {
		t.Fatal("revoked API key should be rejected")
	}
	views := s2.PublicAccounts()
	if len(views) != 1 || views[0].Email != "demo@example.com" {
		t.Fatalf("expected 1 persisted account, got %+v", views)
	}
}

func TestCreateAPIKeyWithCustomSecret(t *testing.T) {
	s, err := Open(t.TempDir(), "admin-pass")
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	rec, plain, err := s.CreateAPIKeyWithSecret("自定义", "vk-995575")
	if err != nil {
		t.Fatalf("CreateAPIKeyWithSecret failed: %v", err)
	}
	if plain != "vk-995575" || rec.Hash == "" || rec.Prefix != "vk-995575..." {
		t.Fatalf("unexpected custom key record: plain=%q rec=%+v", plain, rec)
	}
	if _, ok := s.AuthenticateAPIKey("vk-995575"); !ok {
		t.Fatal("custom key should authenticate")
	}
	if _, _, err := s.CreateAPIKeyWithSecret("duplicate", "vk-995575"); err == nil {
		t.Fatal("duplicate custom key must be rejected")
	}
	for _, invalid := range []string{"sk-995575", "vk-123", "vk-中文密钥", "vk-with space"} {
		if _, _, err := s.CreateAPIKeyWithSecret("bad", invalid); err == nil {
			t.Fatalf("invalid custom key %q must be rejected", invalid)
		}
	}
}

func TestSettingsStreamModeNormalization(t *testing.T) {
	st, err := Open(t.TempDir(), "pass123456")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	updated, err := st.UpdateSettings(func(s *Settings) error {
		s.StreamMode = " NON_STREAM "
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if updated.StreamMode != StreamModeNonStream {
		t.Fatalf("stream mode = %q, want %q", updated.StreamMode, StreamModeNonStream)
	}
	updated, err = st.UpdateSettings(func(s *Settings) error {
		s.StreamMode = "bogus"
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings invalid: %v", err)
	}
	if updated.StreamMode != StreamModeAuto {
		t.Fatalf("invalid stream mode = %q, want auto", updated.StreamMode)
	}
}
