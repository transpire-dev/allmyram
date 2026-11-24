package sshsrv

import (
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram/internal/skew"
	"allmyram/internal/trust"
)

// dialForBanner connects with auth and returns the banner the runner sent
// and the handshake's error.
func (r *rig) dialForBanner(auth ssh.Signer) (string, error) {
	r.t.Helper()
	var banner string
	cfg := &ssh.ClientConfig{
		User:            trust.ClientPrincipal,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(auth)},
		HostKeyCallback: r.hostCallback(runnerName, nil),
		BannerCallback:  func(msg string) error { banner = msg; return nil },
		Timeout:         5 * time.Second,
	}
	nc, err := net.Dial("tcp", r.addr)
	if err != nil {
		r.t.Fatal(err)
	}
	defer nc.Close()
	cc, _, _, err := ssh.NewClientConn(nc, runnerName+":22", cfg)
	if err == nil {
		cc.Close()
	}
	return banner, err
}

// The runner states its time before authentication, so a client it refuses
// still learns it.
func TestBannerStatesTheRunnersTime(t *testing.T) {
	r := newRig(t)
	at := time.Unix(1764000000, 0)
	r.clock.Set(at)
	// Refused: the rig's day key is not valid at the runner's clock.
	auth, _ := r.client()
	banner, err := r.dialForBanner(auth)
	if err == nil {
		t.Fatal("connection accepted")
	}
	got, ok := skew.ParseBanner(banner)
	if !ok || !got.Equal(at) {
		t.Errorf("banner %q, want the runner's time %v", banner, at)
	}
}

// Refusals that look like the two clocks disagree are logged with both
// times; other refusals are not called clock trouble.
func TestSkewLookingRefusalLogged(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		runner time.Time // the runner's clock
		skewed bool
	}{
		{"certificate not valid yet", now.Add(-7 * time.Minute), true},
		{"day key expired moments ago", now.Add(trust.DayKeyLifetime + 2*time.Minute), true},
		{"day key expired long ago", now.Add(trust.DayKeyLifetime + 3*time.Hour), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			auth, _ := r.clientCert(r.day, now, nil, nil)
			r.clock.Set(tc.runner)
			if _, err := r.dialForBanner(auth); err == nil {
				t.Fatal("connection accepted")
			}
			log := r.log.String()
			if got := strings.Contains(log, "clock"); got != tc.skewed {
				t.Errorf("log mentions clocks: %v, want %v; log:\n%s", got, tc.skewed, log)
			}
			if tc.skewed && (!strings.Contains(log, "runner_time=") || !strings.Contains(log, "valid_after=") || !strings.Contains(log, "valid_before=")) {
				t.Errorf("log does not give the runner's time and the certificate's: %s", log)
			}
		})
	}
}
