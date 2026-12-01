// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package trust

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// t0 is the moment every good certificate below is made and checked at.
var t0 = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

func unix(t time.Time) uint64 { return uint64(t.Unix()) }

func secs(d time.Duration) uint64 { return uint64(d / time.Second) }

func ed25519Signer(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	s, err := ssh.NewSignerFromKey(priv)
	must(t, err)
	return s
}

// signed signs a copy of the template c with signer.
func signed(t *testing.T, c *ssh.Certificate, signer ssh.Signer) *ssh.Certificate {
	t.Helper()
	cp := *c
	cp.ValidPrincipals = append([]string(nil), c.ValidPrincipals...)
	must(t, cp.SignCert(rand.Reader, signer))
	return &cp
}

// dayTemplate is an unsigned day-key certificate made at t0, as NewDayKey
// would make it.
func dayTemplate(day ssh.Signer) *ssh.Certificate {
	return &ssh.Certificate{
		Key:             day.PublicKey(),
		CertType:        ssh.UserCert,
		KeyId:           "allmyram day key",
		ValidPrincipals: []string{DayKeyPrincipal},
		ValidAfter:      unix(t0.Add(-Skew)),
		ValidBefore:     unix(t0.Add(DayKeyLifetime)),
	}
}

func TestDayCertRules(t *testing.T) {
	owner, day := p256Signer(t), ed25519Signer(t)
	good := dayTemplate(day)
	must(t, CheckDayCert(owner.PublicKey(), signed(t, good, owner), t0))

	cases := map[string]func(*ssh.Certificate){
		"never expires":    func(c *ssh.Certificate) { c.ValidBefore = ssh.CertTimeInfinity },
		"span 24h11m":      func(c *ssh.Certificate) { c.ValidBefore = c.ValidAfter + secs(24*time.Hour+11*time.Minute) },
		"starts in future": func(c *ssh.Certificate) { c.ValidAfter = unix(t0.Add(time.Minute)) },
		"after before":     func(c *ssh.Certificate) { c.ValidAfter, c.ValidBefore = c.ValidBefore, c.ValidAfter },
		"after equals before": func(c *ssh.Certificate) {
			c.ValidAfter = c.ValidBefore
		},
		"critical option": func(c *ssh.Certificate) { c.CriticalOptions = map[string]string{"force-command": "x"} },
		"host type":       func(c *ssh.Certificate) { c.CertType = ssh.HostCert },
		"extra principal": func(c *ssh.Certificate) { c.ValidPrincipals = append(c.ValidPrincipals, "client") },
		"other principal": func(c *ssh.Certificate) { c.ValidPrincipals = []string{"client"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := *good
			mutate(&c)
			if err := CheckDayCert(owner.PublicKey(), signed(t, &c, owner), t0); err == nil {
				t.Fatal("accepted")
			}
		})
	}

	t.Run("signed by a non-owner key", func(t *testing.T) {
		if err := CheckDayCert(owner.PublicKey(), signed(t, good, p256Signer(t)), t0); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("expired", func(t *testing.T) {
		now := time.Unix(int64(good.ValidBefore), 0)
		if err := CheckDayCert(owner.PublicKey(), signed(t, good, owner), now); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("span 24h10m passes", func(t *testing.T) {
		c := *good
		c.ValidBefore = c.ValidAfter + secs(24*time.Hour+10*time.Minute)
		must(t, CheckDayCert(owner.PublicKey(), signed(t, &c, owner), t0))
	})
	t.Run("tampered after signing", func(t *testing.T) {
		c := signed(t, good, owner)
		c.ValidBefore--
		if err := CheckDayCert(owner.PublicKey(), c, t0); err == nil {
			t.Fatal("accepted")
		}
	})
}

// clientSetup is a good client certificate chain at t0, in pieces a case can
// break one at a time before check signs and verifies it.
type clientSetup struct {
	owner    ssh.Signer
	daySig   ssh.Signer       // the day key's private half
	day      *ssh.Certificate // the signed day-key certificate
	key      ssh.PublicKey    // the client key
	cert     *ssh.Certificate // unsigned client certificate template
	signer   ssh.Signer
	now      time.Time
	revoked  func(ssh.PublicKey) bool
	approval Approval
}

func goodClient(t *testing.T) *clientSetup {
	t.Helper()
	owner, daySig, key := p256Signer(t), ed25519Signer(t), ed25519Pub(t)
	approval, err := SignApproval(owner, key)
	must(t, err)
	s := &clientSetup{
		owner: owner, daySig: daySig, key: key, signer: daySig, now: t0, approval: approval,
		cert: &ssh.Certificate{
			Key:             key,
			CertType:        ssh.UserCert,
			KeyId:           "laptop",
			ValidPrincipals: []string{ClientPrincipal},
			ValidAfter:      unix(t0.Add(-Skew)),
			Permissions: ssh.Permissions{Extensions: map[string]string{
				ExtApproval: string(approval.Marshal()),
			}},
		},
	}
	s.setDay(signed(t, dayTemplate(daySig), owner))
	return s
}

// setDay embeds day in the client certificate and ends the certificate with it.
func (s *clientSetup) setDay(day *ssh.Certificate) {
	s.day = day
	s.cert.ValidBefore = day.ValidBefore
	s.cert.Extensions[ExtDayCert] = string(day.Marshal())
}

func (s *clientSetup) check(t *testing.T) (time.Time, error) {
	t.Helper()
	return CheckClientCert(s.owner.PublicKey(), signed(t, s.cert, s.signer), s.now, s.revoked)
}

func TestClientCertRules(t *testing.T) {
	t.Run("good", func(t *testing.T) {
		s := goodClient(t)
		expires, err := s.check(t)
		must(t, err)
		if want := time.Unix(int64(s.day.ValidBefore), 0); !expires.Equal(want) {
			t.Fatalf("expires %v, want the day key's ValidBefore %v", expires, want)
		}
	})
	t.Run("good with a revocation list that does not name it", func(t *testing.T) {
		s := goodClient(t)
		s.revoked = func(ssh.PublicKey) bool { return false }
		_, err := s.check(t)
		must(t, err)
	})

	cases := map[string]func(*testing.T, *clientSetup){
		"signed directly by the owner": func(t *testing.T, s *clientSetup) { s.signer = s.owner },
		"signed by another key":        func(t *testing.T, s *clientSetup) { s.signer = ed25519Signer(t) },
		"ValidBefore after its day key's": func(t *testing.T, s *clientSetup) {
			s.cert.ValidBefore = s.day.ValidBefore + 1
		},
		"checked after the day key expired": func(t *testing.T, s *clientSetup) {
			s.now = time.Unix(int64(s.day.ValidBefore), 0)
		},
		"never expires": func(t *testing.T, s *clientSetup) { s.cert.ValidBefore = ssh.CertTimeInfinity },
		"starts in future": func(t *testing.T, s *clientSetup) {
			s.cert.ValidAfter = unix(t0.Add(time.Minute))
		},
		"after equals before": func(t *testing.T, s *clientSetup) { s.cert.ValidAfter = s.cert.ValidBefore },
		"no approval extension": func(t *testing.T, s *clientSetup) {
			delete(s.cert.Extensions, ExtApproval)
		},
		"malformed approval": func(t *testing.T, s *clientSetup) {
			s.cert.Extensions[ExtApproval] = "junk"
		},
		"approval for another key": func(t *testing.T, s *clientSetup) {
			a, err := SignApproval(s.owner, ed25519Pub(t))
			must(t, err)
			s.cert.Extensions[ExtApproval] = string(a.Marshal())
		},
		"approval by another owner": func(t *testing.T, s *clientSetup) {
			a, err := SignApproval(p256Signer(t), s.key)
			must(t, err)
			s.cert.Extensions[ExtApproval] = string(a.Marshal())
		},
		"revoked": func(t *testing.T, s *clientSetup) {
			s.revoked = func(k ssh.PublicKey) bool { return bytes.Equal(k.Marshal(), s.key.Marshal()) }
		},
		"critical option": func(t *testing.T, s *clientSetup) {
			s.cert.CriticalOptions = map[string]string{"source-address": "10.0.0.0/8"}
		},
		"host type":            func(t *testing.T, s *clientSetup) { s.cert.CertType = ssh.HostCert },
		"principal not client": func(t *testing.T, s *clientSetup) { s.cert.ValidPrincipals = []string{"root"} },
		"no day-key extension": func(t *testing.T, s *clientSetup) { delete(s.cert.Extensions, ExtDayCert) },
		"malformed day-key extension": func(t *testing.T, s *clientSetup) {
			s.cert.Extensions[ExtDayCert] = "junk"
		},
		"day-key extension holding a plain key": func(t *testing.T, s *clientSetup) {
			s.cert.Extensions[ExtDayCert] = string(s.daySig.PublicKey().Marshal())
		},
		"day-key extension holding a host cert": func(t *testing.T, s *clientSetup) {
			d := dayTemplate(s.daySig)
			d.CertType = ssh.HostCert
			s.setDay(signed(t, d, s.owner))
		},
		"day cert not from owner": func(t *testing.T, s *clientSetup) {
			s.setDay(signed(t, dayTemplate(s.daySig), p256Signer(t)))
		},
		"day cert with a critical option": func(t *testing.T, s *clientSetup) {
			d := dayTemplate(s.daySig)
			d.CriticalOptions = map[string]string{"force-command": "x"}
			s.setDay(signed(t, d, s.owner))
		},
		"day cert spanning ten years": func(t *testing.T, s *clientSetup) {
			d := dayTemplate(s.daySig)
			d.ValidBefore = d.ValidAfter + secs(10*365*24*time.Hour)
			s.setDay(signed(t, d, s.owner))
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			s := goodClient(t)
			breakIt(t, s)
			if _, err := s.check(t); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

const hostName = "smaug"

// hostSetup is a good host certificate chain at t0, like clientSetup.
type hostSetup struct {
	owner  ssh.Signer
	daySig ssh.Signer
	day    *ssh.Certificate
	cert   *ssh.Certificate
	signer ssh.Signer
	now    time.Time
	hc     HostCheck
}

func goodHost(t *testing.T) *hostSetup {
	t.Helper()
	owner, daySig, hostKey := p256Signer(t), ed25519Signer(t), ed25519Pub(t)
	s := &hostSetup{
		owner: owner, daySig: daySig, signer: daySig, now: t0,
		hc: HostCheck{Name: hostName, HostKey: hostKey, Role: RoleRunner},
		cert: &ssh.Certificate{
			Key:             hostKey,
			CertType:        ssh.HostCert,
			KeyId:           hostName,
			ValidPrincipals: []string{hostName},
			ValidAfter:      unix(t0.Add(-Skew)),
			ValidBefore:     unix(t0.Add(HostLifetime)),
			Permissions:     ssh.Permissions{Extensions: map[string]string{ExtRole: string(RoleRunner)}},
		},
	}
	s.setDay(signed(t, dayTemplate(daySig), owner))
	return s
}

func (s *hostSetup) setDay(day *ssh.Certificate) {
	s.day = day
	s.cert.Extensions[ExtDayCert] = string(day.Marshal())
}

func (s *hostSetup) check(t *testing.T) error {
	t.Helper()
	return CheckHostCert(s.owner.PublicKey(), signed(t, s.cert, s.signer), s.now, s.hc)
}

// hostCases each break one rule that holds whether or not expiry is ignored.
var hostCases = map[string]func(*testing.T, *hostSetup){
	"wrong Name":                             func(t *testing.T, s *hostSetup) { s.hc.Name = "other" },
	"HostKey differs from the certified key": func(t *testing.T, s *hostSetup) { s.hc.HostKey = ed25519Pub(t) },
	"principal not the name": func(t *testing.T, s *hostSetup) {
		s.cert.ValidPrincipals = []string{"other"}
	},
	"user type": func(t *testing.T, s *hostSetup) { s.cert.CertType = ssh.UserCert },
	"ValidBefore after day ValidBefore + 30d": func(t *testing.T, s *hostSetup) {
		// A 30-day span starting just after the day key expired, checked
		// at its start, breaks only the end-date bound.
		s.cert.ValidAfter = s.day.ValidBefore + 1
		s.cert.ValidBefore = s.cert.ValidAfter + secs(HostLifetime)
		s.now = time.Unix(int64(s.cert.ValidAfter), 0)
	},
	"span 30d11m": func(t *testing.T, s *hostSetup) {
		s.cert.ValidBefore = s.cert.ValidAfter + secs(HostLifetime+11*time.Minute)
	},
	"never expires":       func(t *testing.T, s *hostSetup) { s.cert.ValidBefore = ssh.CertTimeInfinity },
	"starts in future":    func(t *testing.T, s *hostSetup) { s.cert.ValidAfter = unix(t0.Add(time.Minute)) },
	"after equals before": func(t *testing.T, s *hostSetup) { s.cert.ValidAfter = s.cert.ValidBefore },
	"critical option": func(t *testing.T, s *hostSetup) {
		s.cert.CriticalOptions = map[string]string{"force-command": "x"}
	},
	"signed by a key other than its day key": func(t *testing.T, s *hostSetup) { s.signer = ed25519Signer(t) },
	"signed directly by the owner":           func(t *testing.T, s *hostSetup) { s.signer = s.owner },
	"no day-key extension":                   func(t *testing.T, s *hostSetup) { delete(s.cert.Extensions, ExtDayCert) },
	"no role extension":                      func(t *testing.T, s *hostSetup) { delete(s.cert.Extensions, ExtRole) },
	"role sink, checked as a runner":         func(t *testing.T, s *hostSetup) { s.cert.Extensions[ExtRole] = "sink" },
	"role runner, checked as a sink":         func(t *testing.T, s *hostSetup) { s.hc.Role = "sink" },
	"role differs only in case":              func(t *testing.T, s *hostSetup) { s.cert.Extensions[ExtRole] = "Runner" },
	"role empty in both":                     func(t *testing.T, s *hostSetup) { s.cert.Extensions[ExtRole], s.hc.Role = "", "" },
	"check names no role":                    func(t *testing.T, s *hostSetup) { s.hc.Role = "" },
	"day cert not from owner": func(t *testing.T, s *hostSetup) {
		s.setDay(signed(t, dayTemplate(s.daySig), p256Signer(t)))
	},
	"day cert of host type": func(t *testing.T, s *hostSetup) {
		d := dayTemplate(s.daySig)
		d.CertType = ssh.HostCert
		s.setDay(signed(t, d, s.owner))
	},
	"day cert with a critical option": func(t *testing.T, s *hostSetup) {
		d := dayTemplate(s.daySig)
		d.CriticalOptions = map[string]string{"force-command": "x"}
		s.setDay(signed(t, d, s.owner))
	},
	"day cert spanning ten years": func(t *testing.T, s *hostSetup) {
		d := dayTemplate(s.daySig)
		d.ValidBefore = d.ValidAfter + secs(10*365*24*time.Hour)
		s.setDay(signed(t, d, s.owner))
	},
	"day cert never expires": func(t *testing.T, s *hostSetup) {
		d := dayTemplate(s.daySig)
		d.ValidBefore = ssh.CertTimeInfinity
		s.setDay(signed(t, d, s.owner))
	},
	"day cert starts in future": func(t *testing.T, s *hostSetup) {
		d := dayTemplate(s.daySig)
		d.ValidAfter = unix(t0.Add(time.Minute))
		s.setDay(signed(t, d, s.owner))
	},
}

func TestHostCertRules(t *testing.T) {
	t.Run("good", func(t *testing.T) { must(t, goodHost(t).check(t)) })
	t.Run("checked 20 days after its day key expired", func(t *testing.T) {
		s := goodHost(t)
		s.now = time.Unix(int64(s.day.ValidBefore), 0).Add(20 * 24 * time.Hour)
		must(t, s.check(t))
	})
	t.Run("span 30d10m passes", func(t *testing.T) {
		s := goodHost(t)
		s.cert.ValidBefore = s.cert.ValidAfter + secs(HostLifetime+10*time.Minute)
		must(t, s.check(t))
	})
	t.Run("expired", func(t *testing.T) {
		s := goodHost(t)
		s.now = time.Unix(int64(s.cert.ValidBefore), 0)
		if err := s.check(t); err == nil {
			t.Fatal("accepted")
		}
	})
	for name, breakIt := range hostCases {
		t.Run(name, func(t *testing.T) {
			s := goodHost(t)
			breakIt(t, s)
			if err := s.check(t); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestHostCertIgnoreExpiry(t *testing.T) {
	t.Run("expired host cert from an expired day key", func(t *testing.T) {
		s := goodHost(t)
		s.now = time.Unix(int64(s.cert.ValidBefore), 0).Add(24 * time.Hour)
		if err := s.check(t); err == nil {
			t.Fatal("accepted without IgnoreExpiry")
		}
		s.hc.IgnoreExpiry = true
		must(t, s.check(t))
	})
	for name, breakIt := range hostCases {
		t.Run(name, func(t *testing.T) {
			s := goodHost(t)
			breakIt(t, s)
			s.hc.IgnoreExpiry = true
			if err := s.check(t); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

// TestSkewTolerated: certificates made at laptop time t0, backdated by Skew,
// pass on a runner whose clock is 4 minutes behind.
func TestSkewTolerated(t *testing.T) {
	behind := t0.Add(-4 * time.Minute)
	c := goodClient(t)
	c.now = behind
	if _, err := c.check(t); err != nil {
		t.Fatalf("client: %v", err)
	}
	h := goodHost(t)
	h.now = behind
	if err := h.check(t); err != nil {
		t.Fatalf("host: %v", err)
	}
}

func TestDayCertOf(t *testing.T) {
	s := goodClient(t)
	cert := signed(t, s.cert, s.signer)
	day, err := DayCertOf(cert)
	must(t, err)
	if !bytes.Equal(day.Marshal(), s.day.Marshal()) {
		t.Fatal("day cert changed")
	}
	delete(cert.Extensions, ExtDayCert)
	if _, err := DayCertOf(cert); err == nil {
		t.Fatal("no extension accepted")
	}
}
