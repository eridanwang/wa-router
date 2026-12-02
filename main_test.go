package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func testOptions(dir string) options {
	return options{dataDir: dir, limitIP: 200, limitTotal: 30000}
}

func TestSecondInstanceIsRefused(t *testing.T) {
	dir := t.TempDir()
	a, err := openApp(testOptions(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	if _, err := openApp(testOptions(dir)); !errors.Is(err, errAlreadyRunning) {
		t.Fatalf("second instance: %v", err)
	}
}

func TestRefusesDataDirectoryOfAnotherUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("only root can hand a directory to another user")
	}
	dir := t.TempDir()
	if err := os.Chown(dir, 4242, 4242); err != nil {
		t.Fatal(err)
	}
	_, err := openApp(testOptions(dir))
	if err == nil || !strings.Contains(err.Error(), "sudo -u 4242") {
		t.Fatalf("got %v", err)
	}
}

func TestFirstStartCreatesPrivateDataDirectory(t *testing.T) {
	dir := t.TempDir() + "/data"
	a, err := openApp(testOptions(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	for path, mode := range map[string]os.FileMode{dir: 0o700, dir + "/main.db": 0o600, dir + "/setup.txt": 0o600} {
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v; want %v", path, fi.Mode().Perm(), err, mode)
		}
	}
	s := a.snap.Load()
	if len(s.cookieKey) != 32 || len(s.sessionKey) != 32 || len(s.originSecret) != 48 || s.tzName != "Asia/Shanghai" || s.memoryDays != 30 {
		t.Fatalf("first-start settings %+v", s)
	}
}

func TestSetupTokenSurvivesRestartAndResetAdmin(t *testing.T) {
	dir := t.TempDir()
	a, err := openApp(testOptions(dir))
	if err != nil {
		t.Fatal(err)
	}
	token := a.setupToken
	a.close()
	if token == "" || readSetupFile(dir) != token {
		t.Fatalf("token %q, setup.txt %q", token, readSetupFile(dir))
	}
	a, err = openApp(testOptions(dir))
	if err != nil {
		t.Fatal(err)
	}
	if a.setupToken != token {
		t.Fatal("a restart replaced the setup token shown before")
	}
	// Finish setup, then reset.
	if err := a.store.saveSettings(context.Background(), map[string]string{"password_hash": hashPassword(adminPassword), "setup_token_hash": ""}); err != nil {
		t.Fatal(err)
	}
	if code := resetAdminCommand([]string{"-data", dir}); code != 1 {
		t.Fatalf("reset-admin while running: exit %d, want 1", code)
	}
	oldKey := string(a.snap.Load().sessionKey)
	a.close()
	if code := resetAdminCommand([]string{"-data", dir}); code != 0 {
		t.Fatalf("reset-admin: exit %d", code)
	}
	a, err = openApp(testOptions(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	s := a.snap.Load()
	if s.passwordHash != "" || s.sessionVersion != 2 || a.setupToken == "" || a.setupToken == token ||
		hashToken(a.setupToken) != s.setupTokenHash {
		t.Fatalf("after reset-admin: hash %q, version %d, token %q", s.passwordHash, s.sessionVersion, a.setupToken)
	}
	if string(s.sessionKey) == oldKey || len(s.sessionKey) != 32 {
		t.Fatal("reset-admin kept the key that signs admin sessions")
	}
}

func TestRefusesDamagedSettings(t *testing.T) {
	for _, tt := range []struct{ key, value, want string }{
		{"session_key", "", "signing keys"},
		{"cookie_key", "abcd", "signing keys"},
		{"admin_path", "", "admin path"},
		{"admin_path", "/x", "admin path"},
	} {
		dir := t.TempDir()
		a, err := openApp(testOptions(dir))
		if err != nil {
			t.Fatal(err)
		}
		if err := a.store.saveSettings(context.Background(), map[string]string{tt.key: tt.value}); err != nil {
			t.Fatal(err)
		}
		a.close()
		if _, err := openApp(testOptions(dir)); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s = %q: got %v, want an error about the %s", tt.key, tt.value, err, tt.want)
		}
	}
}
