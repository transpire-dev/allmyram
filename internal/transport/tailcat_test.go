package transport

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tailscale.com/types/key"
)

func someone() []key.NodePublic { return []key.NodePublic{key.NewNode().Public()} }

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
