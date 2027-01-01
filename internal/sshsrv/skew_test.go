// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package sshsrv

import (
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram.org/internal/skew"
	"allmyram.org/internal/trust"
	"allmyram.org/internal/trust/trusttest"
)

// dialForBanner connects with auth and returns the banner the runner sent
// and the handshake's error.
func (r *rig) dialForBanner(auth ssh.Signer) (string, error) {
	r.t.Helper()
	var banner string
	cfg := &ssh.ClientConfig{
		User:              trust.ClientPrincipal,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(auth)},
		HostKeyAlgorithms: []string{ssh.CertAlgoMLDSA87P384},
		HostKeyCallback:   r.hostCallback(runnerName, nil),
		BannerCallback:    func(msg string) error { banner = msg; return nil },
		Timeout:           5 * time.Second,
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
	got, off, ok := skew.ParseBanner(banner)
	if !ok || !got.Equal(at) {
		t.Errorf("banner %q, want the runner's time %v", banner, at)
	}
	if off.Kind != skew.Unknown {
		t.Errorf("banner %q states an offset with no ClockOffset set", banner)
	}
}

// The banner carries what the runner knows of its own clock.
func TestBannerStatesTheRunnersOffset(t *testing.T) {
	r := newRigConfig(t, func(_ *rig, c *Config) {
		c.ClockOffset = func() skew.Offset { return skew.Offset{Kind: skew.Measured, Fast: 7 * time.Minute} }
	}, nil)
	auth, _ := r.client()
	banner, _ := r.dialForBanner(auth)
	if _, off, ok := skew.ParseBanner(banner); !ok || off.Kind != skew.Measured || off.Fast != 7*time.Minute {
		t.Errorf("banner %q, want the offset 7m fast", banner)
	}
}

// Refusals that look like the two clocks disagree are logged with both
// times; other refusals are not called clock trouble.
func TestSkewLookingRefusalLogged(t *testing.T) {
	now := time.Now()
	fresh := func(r *rig) ssh.Signer { s, _ := r.clientCert(r.day, now, nil, nil); return s }
	revoked := func(r *rig) ssh.Signer {
		s, key := r.clientCert(r.day, now, nil, nil)
		if _, err := r.srv.AddRevocations([]trust.Revocation{r.revocation(key)}); err != nil {
			r.t.Fatal(err)
		}
		return s
	}
	otherOwner := func(r *rig) ssh.Signer {
		other := newOwner(r.t)
		key := trusttest.HybridSigner(r.t)
		approval, err := trust.SignApproval(other, key.PublicKey())
		if err != nil {
			r.t.Fatal(err)
		}
		cert, err := newDayKey(r.t, other, now).SignClient(key.PublicKey(), approval, now)
		if err != nil {
			r.t.Fatal(err)
		}
		return certSigner(r.t, key, cert)
	}
	for _, tc := range []struct {
		name   string
		auth   func(*rig) ssh.Signer
		runner time.Time // the runner's clock
		skewed bool
	}{
		{"certificate not valid yet", fresh, now.Add(-7 * time.Minute), true},
		{"day key expired moments ago", fresh, now.Add(trust.DayKeyLifetime + 2*time.Minute), true},
		{"day key expired long ago", fresh, now.Add(trust.DayKeyLifetime + 3*time.Hour), false},
		// Refused whatever the time: the clocks are not to blame.
		{"revoked key, not valid yet", revoked, now.Add(-7 * time.Minute), false},
		{"another owner's, not valid yet", otherOwner, now.Add(-7 * time.Minute), false},
		{"another owner's, expired moments ago", otherOwner, now.Add(trust.DayKeyLifetime + 2*time.Minute), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var disagreements atomic.Int32
			r := newRigConfig(t, func(_ *rig, c *Config) { c.OnSkewedRefusal = func() { disagreements.Add(1) } }, nil)
			auth := tc.auth(r)
			r.clock.Set(tc.runner)
			if _, err := r.dialForBanner(auth); err == nil {
				t.Fatal("connection accepted")
			}
			log := r.log.String()
			if got := strings.Contains(log, "clock"); got != tc.skewed {
				t.Errorf("log mentions clocks: %v, want %v; log:\n%s", got, tc.skewed, log)
			}
			want := int32(0)
			if tc.skewed {
				want = 1
			}
			if got := disagreements.Load(); got != want {
				t.Errorf("OnSkewedRefusal called %d times, want %d", got, want)
			}
			if tc.skewed && (!strings.Contains(log, "runner_time=") || !strings.Contains(log, "valid_after=") || !strings.Contains(log, "valid_before=")) {
				t.Errorf("log does not give the runner's time and the certificate's: %s", log)
			}
		})
	}
}
