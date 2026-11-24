package owner

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"allmyram/internal/laptopdir"
	"allmyram/internal/trust"
	"allmyram/internal/trust/trusttest"
)

func TestInfoNeverSigns(t *testing.T) {
	l, agent := newLaptop(t, -time.Hour)
	var info Info
	var err error
	n := signsDuring(agent, func() { info, err = l.Info(ctx) })
	must(t, err)
	if n != 0 {
		t.Errorf("Info asked for %d signatures with an expired day key, want 0", n)
	}
	if !info.DayKeyExpires.Before(now) {
		t.Errorf("DayKeyExpires = %s, want before %s", info.DayKeyExpires, now)
	}
}

func TestInfoReports(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	ownerPub, err := l.Dir.OwnerPub()
	must(t, err)
	owner := ownerSigner(t, l)
	for range 2 {
		r, err := trust.SignRevocation(owner, trusttest.Ed25519Signer(t).PublicKey())
		must(t, err)
		must(t, l.Dir.UpdateRevocations(func(revs *trust.Revocations) error {
			_, err := revs.Merge([]trust.Revocation{r})
			return err
		}))
	}
	setRunner(t, l, "smaug", laptopdir.RunnerEntry{Address: "a", HostKey: "k"})
	setRunner(t, l, "balrog", laptopdir.RunnerEntry{Address: "b", HostKey: "k"})
	seen := time.Unix(now.Add(20*24*time.Hour).Unix(), 0)
	must(t, l.Dir.RecordHostExpiry("smaug", seen))
	must(t, l.Dir.RecordHostExpiry("gone", seen)) // no longer in client.json

	info, err := l.Info(ctx)
	must(t, err)
	if info.OwnerFingerprint != ssh.FingerprintSHA256(ownerPub) {
		t.Errorf("OwnerFingerprint = %q, want %q", info.OwnerFingerprint, ssh.FingerprintSHA256(ownerPub))
	}
	if !info.OwnerInAgent || info.AgentErr != nil {
		t.Errorf("OwnerInAgent = %v, AgentErr = %v; the agent holds the owner key", info.OwnerInAgent, info.AgentErr)
	}
	if want := ssh.FingerprintSHA256(activeKey(t, l)); info.ClientKeyFingerprint != want {
		t.Errorf("ClientKeyFingerprint = %q, want %q", info.ClientKeyFingerprint, want)
	}
	if !info.ApprovalOK || info.ClientKeyRevoked {
		t.Errorf("ApprovalOK = %v, ClientKeyRevoked = %v; want an approved, unrevoked key", info.ApprovalOK, info.ClientKeyRevoked)
	}
	wantEnds := time.Unix(now.Add(10*time.Hour).Unix(), 0)
	if !info.DayKeyExpires.Equal(wantEnds) || !info.ClientCertExpires.Equal(wantEnds) {
		t.Errorf("day key ends %s, client certificate %s; want both %s", info.DayKeyExpires, info.ClientCertExpires, wantEnds)
	}
	want := []RunnerInfo{{Name: "balrog"}, {Name: "smaug", HostCertExpires: seen}}
	if !slices.EqualFunc(info.Runners, want, func(a, b RunnerInfo) bool {
		return a.Name == b.Name && a.HostCertExpires.Equal(b.HostCertExpires)
	}) {
		t.Errorf("Runners = %v, want %v", info.Runners, want)
	}
	if info.Revocations != 2 {
		t.Errorf("Revocations = %d, want 2", info.Revocations)
	}
}

func TestInfoApprovalOfAnotherKey(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	other, err := trust.SignApproval(ownerSigner(t, l), trusttest.Ed25519Signer(t).PublicKey())
	must(t, err)
	must(t, os.WriteFile(l.Dir.File(laptopdir.ApprovalFile), other.Marshal(), 0o600))
	info, err := l.Info(ctx)
	must(t, err)
	if info.ApprovalOK {
		t.Error("ApprovalOK with an approval of another key")
	}
}

func TestInfoWithoutFiles(t *testing.T) {
	// Missing derived files read as not there, not as a failure.
	l, _ := newLaptop(t, 10*time.Hour)
	for _, f := range []string{laptopdir.ApprovalFile, laptopdir.DayCertFile, laptopdir.ClientCertFile} {
		must(t, os.Remove(l.Dir.File(f)))
	}
	info, err := l.Info(ctx)
	must(t, err)
	if info.ApprovalOK || !info.DayKeyExpires.IsZero() || !info.ClientCertExpires.IsZero() {
		t.Errorf("Info = %+v; want no approval and zero expiries", info)
	}
}

func TestInfoShowsRevokedActiveKey(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	r, err := trust.SignRevocation(ownerSigner(t, l), activeKey(t, l))
	must(t, err)
	must(t, l.Dir.UpdateRevocations(func(revs *trust.Revocations) error {
		_, err := revs.Merge([]trust.Revocation{r})
		return err
	}))
	info, err := l.Info(ctx)
	must(t, err)
	if !info.ClientKeyRevoked {
		t.Error("ClientKeyRevoked is false, but the laptop holds a revocation of its own key")
	}
}

func TestInfoWithoutAgent(t *testing.T) {
	l, _ := newLaptop(t, 10*time.Hour)
	must(t, l.Dir.UpdateConfig(func(c *laptopdir.Config) error {
		c.OwnerAgentSocket = filepath.Join(t.TempDir(), "no-agent")
		return nil
	}))
	info, err := l.Info(ctx)
	must(t, err)
	if info.OwnerInAgent || info.AgentErr == nil {
		t.Errorf("OwnerInAgent = %v, AgentErr = %v; want false and the reason", info.OwnerInAgent, info.AgentErr)
	}
	if info.OwnerFingerprint == "" || info.ClientKeyFingerprint == "" || !info.ApprovalOK || info.DayKeyExpires.IsZero() {
		t.Errorf("Info = %+v; the rest should be filled without the agent", info)
	}
}
