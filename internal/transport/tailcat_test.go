package transport

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tailscale.com/types/key"
)

func someone() []key.NodePublic { return []key.NodePublic{key.NewNode().Public()} }

// The .addr file holds a secret, so it ends up 0600 even when it replaces a
// file that was readable by others.
func TestWriteFileAtomicTightensAnExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.addr")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil { // past the umask
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, []byte("new\n")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %04o, want 0600", info.Mode().Perm())
	}
	if b, _ := os.ReadFile(path); string(b) != "new\n" {
		t.Errorf("content %q", b)
	}
}

func TestListenRefusesEmptyAllowList(t *testing.T) {
	_, err := Listen(context.Background(), filepath.Join(t.TempDir(), "k"), nil, func(net.Conn) {})
	if err == nil || !strings.Contains(err.Error(), "empty allow list") {
		t.Errorf("err = %v", err)
	}
}

func TestListenRefusesKeyFileWiderThan0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k")
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Listen(context.Background(), path, someone(), func(net.Conn) {})
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "0644") {
		t.Errorf("err = %v", err)
	}
	if _, err := Dial(context.Background(), "tcx", path, nil); err == nil || !strings.Contains(err.Error(), "0644") {
		t.Errorf("Dial err = %v", err)
	}
}

func TestListenRefusesKeyFileWithoutPresharedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k")
	k := key.NewNode()
	text, _ := k.MarshalText()
	body := `{"Private":"` + string(text) + `","Region":{"RegionID":1,"RegionCode":"x","Nodes":[]}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Listen(context.Background(), path, someone(), func(net.Conn) {})
	if err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Errorf("err = %v", err)
	}
}

// Dial must never make an identity: a new one is in no runner's allow list,
// and every connection would then fail as if the runner were down.
func TestDialNeverCreatesClientIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tailcat.json")
	if _, err := Dial(context.Background(), "tcx", path, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Dial err = %v, want one that says the identity does not exist", err)
	}
	if _, err := LoadClientPublicKey(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("LoadClientPublicKey err = %v, want not-exist", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an identity was created: %v", err)
	}
}

// Two `allmyram client-key`s racing to make the identity must agree on one.
func TestClientPublicKeyConcurrentCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tailcat.json")
	const n = 16
	keys := make([]key.NodePublic, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { keys[i], errs[i] = ClientPublicKey(path) })
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("call %d: %v", i, errs[i])
		}
		if keys[i] != keys[0] {
			t.Fatalf("call %d got %v, call 0 got %v", i, keys[i], keys[0])
		}
	}
	if k, err := LoadClientPublicKey(path); err != nil || k != keys[0] {
		t.Errorf("stored identity %v, %v; want %v", k, err, keys[0])
	}
}
