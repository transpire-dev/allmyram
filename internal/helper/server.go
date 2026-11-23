//go:build linux

package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram/internal/cgroup"
	"allmyram/internal/cri"
)

// ServerConfig is the helper's own configuration. Nothing in it ever comes
// from a request: the helper holds containerd's socket, so the runner may only
// name a run and describe a job.
type ServerConfig struct {
	Socket        string `json:"socket"`         // where the runner connects
	CRISocket     string `json:"cri_socket"`     // containerd's CRI socket
	CgroupRoot    string `json:"cgroup_root"`    // delegated cgroup that holds one cgroup per job
	StagingRoot   string `json:"staging_root"`   // the runner stages <StagingRoot>/<runID> here
	WorkspaceRoot string `json:"workspace_root"` // helper-owned; a running job's workspace lives here
	LogRoot       string `json:"log_root"`       // CRI logs go to <LogRoot>/<runID>/
	AllowedUID    uint32 `json:"allowed_uid"`    // the only uid that may connect (the runner's)
	RunnerUID     int64  `json:"runner_uid"`     // the job's main container runs as this uid...
	RunnerGID     int64  `json:"runner_gid"`     // ...and gid, so its files belong to the runner
	// SelfCgroup, if set, is a leaf cgroup the helper moves itself into at
	// start, so the cgroup above it may hand controllers to CgroupRoot
	// (cgroup v2 allows no processes in a cgroup whose children have
	// controllers enabled).
	SelfCgroup string `json:"self_cgroup,omitempty"`
	// Logger receives a line per request outcome; nil means slog.Default().
	Logger *slog.Logger `json:"-"`
}

// cgroupMount is where cgroup v2 is mounted; containerd takes cgroup_parent
// relative to it.
const cgroupMount = "/sys/fs/cgroup"

// jobControllers are the controllers a job's cgroup carries limits for.
const jobControllers = "+cpu +memory +pids"

// cleanupTimeout bounds undoing a failed Create, which runs even after the
// request's context is cancelled.
const cleanupTimeout = 30 * time.Second

type server struct {
	cfg ServerConfig
	cri *cri.Client
	log *slog.Logger
	// mu serialises Create and Stop, so a run is never torn down while it is
	// being set up.
	mu sync.Mutex
}

// Serve answers requests on cfg.Socket until ctx is cancelled.
func Serve(ctx context.Context, cfg ServerConfig) error {
	for name, v := range map[string]string{
		"socket": cfg.Socket, "cri_socket": cfg.CRISocket, "cgroup_root": cfg.CgroupRoot,
		"staging_root": cfg.StagingRoot, "workspace_root": cfg.WorkspaceRoot, "log_root": cfg.LogRoot,
	} {
		if v == "" {
			return fmt.Errorf("helper: %s is not configured", name)
		}
	}
	if cfg.SelfCgroup != "" {
		if err := enterLeafCgroup(cfg.SelfCgroup, cfg.CgroupRoot, os.Getpid()); err != nil {
			return err
		}
	}
	c, err := cri.New(cfg.CRISocket)
	if err != nil {
		return err
	}
	defer c.Close()
	s := &server{cfg: cfg, cri: c, log: cfg.Logger}
	if s.log == nil {
		s.log = slog.Default()
	}

	// A socket left by an earlier helper would make Listen fail.
	if fi, err := os.Lstat(cfg.Socket); err == nil && fi.Mode()&fs.ModeSocket != 0 {
		_ = os.Remove(cfg.Socket)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: cfg.Socket, Net: "unix"})
	if err != nil {
		return fmt.Errorf("helper: listen: %w", err)
	}
	// Anyone may connect; checkPeer then refuses every uid but AllowedUID.
	if err := os.Chmod(cfg.Socket, 0o666); err != nil {
		ln.Close()
		return fmt.Errorf("helper: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()

	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("helper: accept: %w", err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.handle(ctx, conn)
		}()
	}
}

func (s *server) handle(ctx context.Context, conn *net.UnixConn) {
	defer conn.Close()
	if err := checkPeer(conn, s.cfg.AllowedUID); err != nil {
		s.log.Warn("refused connection", "err", err)
		return
	}
	var req request
	if err := json.NewDecoder(io.LimitReader(conn, maxRequestBytes)).Decode(&req); err != nil {
		s.log.Warn("unreadable request", "err", err)
		return
	}
	var resp any
	switch {
	case req.Create != nil && req.Stop == nil && req.Status == nil:
		resp = s.create(ctx, *req.Create)
	case req.Stop != nil && req.Create == nil && req.Status == nil:
		resp = s.stop(ctx, req.Stop.RunID)
	case req.Status != nil && req.Create == nil && req.Stop == nil:
		resp = s.status(ctx, req.Status.RunID)
	default:
		s.log.Warn("request names no single operation")
		return
	}
	if err := json.NewEncoder(conn).Encode(resp); err != nil {
		s.log.Warn("could not send response", "err", err)
	}
}

// checkPeer refuses a connection unless the process at the other end runs as allowedUID.
func checkPeer(conn *net.UnixConn, allowedUID uint32) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return fmt.Errorf("helper: peer: %w", err)
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return fmt.Errorf("helper: peer: %w", err)
	}
	if credErr != nil {
		return fmt.Errorf("helper: peer credentials: %w", credErr)
	}
	if cred.Uid != allowedUID {
		return fmt.Errorf("helper: peer uid %d is not allowed (pid %d)", cred.Uid, cred.Pid)
	}
	return nil
}

func (s *server) create(ctx context.Context, r CreateRequest) CreateResponse {
	ip, err := s.doCreate(ctx, r)
	if err != nil {
		s.log.Warn("create failed", "run_id", r.RunID, "err", err)
		return CreateResponse{Error: err.Error()}
	}
	s.log.Info("created", "run_id", r.RunID, "pod_ip", ip)
	return CreateResponse{PodIP: ip}
}

func (s *server) doCreate(ctx context.Context, r CreateRequest) (ip string, err error) {
	if !runIDPattern.MatchString(r.RunID) {
		return "", fmt.Errorf("helper: run id %q is not of the form r-<16 hex digits>", r.RunID)
	}
	if err := r.Job.Validate(); err != nil {
		return "", err
	}
	images := []string{r.Job.Image}
	for _, svc := range r.Job.Services {
		images = append(images, svc.Image)
	}
	for _, ref := range images {
		if err := checkImageRef(ctx, ref); err != nil {
			return "", err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// undo holds the steps that reverse what has been done so far, run in
	// reverse order if a later step fails.
	var undo []func(context.Context) error
	defer func() {
		if err == nil {
			return
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		for i := len(undo) - 1; i >= 0; i-- {
			if uerr := undo[i](cctx); uerr != nil {
				err = fmt.Errorf("%w (and undoing it: %v)", err, uerr)
			}
		}
	}()

	staging := filepath.Join(s.cfg.StagingRoot, r.RunID)
	workspace := filepath.Join(s.cfg.WorkspaceRoot, r.RunID)
	if err := os.Rename(staging, workspace); err != nil {
		return "", fmt.Errorf("helper: move workspace into place: %w", err)
	}
	undo = append(undo, func(context.Context) error { return os.Rename(workspace, staging) })

	cgPath := filepath.Join(s.cfg.CgroupRoot, r.RunID)
	parent, err := cgroupParent(cgPath)
	if err != nil {
		return "", err
	}
	logDir := filepath.Join(s.cfg.LogRoot, r.RunID)
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return "", fmt.Errorf("helper: log dir: %w", err)
	}
	spec, err := BuildPodSpec(r.RunID, r.Job, parent, s.cfg.WorkspaceRoot, logDir, s.cfg.RunnerUID, s.cfg.RunnerGID)
	if err != nil {
		return "", err
	}
	if _, err := cgroup.Create(s.cfg.CgroupRoot, r.RunID, r.Job.Limits); err != nil {
		return "", err
	}
	undo = append(undo, func(context.Context) error { return cgroup.Remove(cgPath) })

	for _, ref := range images {
		if err := s.cri.EnsureImage(ctx, ref); err != nil {
			return "", err
		}
	}

	// Registered before RunPod: a pod that failed half-way may still exist.
	undo = append(undo, func(cctx context.Context) error { return s.removePods(cctx, r.RunID) })
	podID, err := s.cri.RunPod(ctx, spec.Sandbox, RuntimeHandler)
	if err != nil {
		return "", err
	}
	for _, ctr := range append(spec.Services, spec.Main) {
		if _, err := s.cri.StartContainer(ctx, podID, ctr, spec.Sandbox); err != nil {
			return "", err
		}
	}
	return s.cri.PodIP(ctx, podID)
}

func (s *server) stop(ctx context.Context, runID string) StopResponse {
	if err := s.doStop(ctx, runID); err != nil {
		s.log.Warn("stop failed", "run_id", runID, "err", err)
		return StopResponse{Error: err.Error()}
	}
	s.log.Info("stopped", "run_id", runID)
	return StopResponse{}
}

// doStop removes whatever is left of a run; parts already gone are skipped.
func (s *server) doStop(ctx context.Context, runID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("helper: run id %q is not of the form r-<16 hex digits>", runID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.removePods(ctx, runID); err != nil {
		return err
	}
	if err := cgroup.Remove(filepath.Join(s.cfg.CgroupRoot, runID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	workspace := filepath.Join(s.cfg.WorkspaceRoot, runID)
	if _, err := os.Lstat(workspace); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := os.Rename(workspace, filepath.Join(s.cfg.StagingRoot, runID)); err != nil {
		return fmt.Errorf("helper: move workspace back: %w", err)
	}
	return nil
}

// removePods stops and removes every pod sandbox labelled with runID.
func (s *server) removePods(ctx context.Context, runID string) error {
	ids, err := s.cri.PodsLabelled(ctx, map[string]string{LabelRunID: runID})
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.cri.RemovePod(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) status(ctx context.Context, runID string) StatusResponse {
	resp, err := s.doStatus(ctx, runID)
	if err != nil {
		return StatusResponse{State: StateUnknown, Error: err.Error()}
	}
	return resp
}

func (s *server) doStatus(ctx context.Context, runID string) (StatusResponse, error) {
	if !runIDPattern.MatchString(runID) {
		return StatusResponse{}, fmt.Errorf("helper: run id %q is not of the form r-<16 hex digits>", runID)
	}
	ids, err := s.cri.PodsLabelled(ctx, map[string]string{LabelRunID: runID})
	if err != nil {
		return StatusResponse{}, err
	}
	switch len(ids) {
	case 0:
		return StatusResponse{State: StateUnknown}, nil
	case 1:
	default:
		return StatusResponse{}, fmt.Errorf("helper: %d pod sandboxes carry run id %s", len(ids), runID)
	}
	st, err := s.cri.ContainerStatus(ctx, ids[0], mainName)
	if err != nil {
		return StatusResponse{}, err
	}
	if st == nil {
		return StatusResponse{State: StateUnknown}, nil
	}
	resp := StatusResponse{LogPath: filepath.Join(s.cfg.LogRoot, runID, mainName+".log")}
	switch st.State {
	case runtimeapi.ContainerState_CONTAINER_CREATED, runtimeapi.ContainerState_CONTAINER_RUNNING:
		resp.State = StateRunning
	case runtimeapi.ContainerState_CONTAINER_EXITED:
		resp.State = StateExited
		resp.ExitCode = int(st.ExitCode)
		resp.Reason = st.Reason
	default:
		resp.State = StateUnknown
	}
	if resp.MemoryPeak, err = cgroup.Peak(filepath.Join(s.cfg.CgroupRoot, runID)); err != nil {
		return StatusResponse{}, err
	}
	return resp, nil
}

// cgroupParent turns a cgroup's path into the form containerd's cgroupfs
// driver takes as cgroup_parent: absolute within the cgroup hierarchy.
func cgroupParent(path string) (string, error) {
	rel, err := filepath.Rel(cgroupMount, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("helper: cgroup %s is not under %s", path, cgroupMount)
	}
	return "/" + rel, nil
}

// enterLeafCgroup moves pid into the leaf cgroup self, then enables the job
// controllers in self's parent and in jobsRoot. The move has to come first:
// cgroup v2 refuses to enable controllers for the children of a cgroup that
// still holds processes.
func enterLeafCgroup(self, jobsRoot string, pid int) error {
	if err := os.MkdirAll(self, 0o755); err != nil {
		return fmt.Errorf("helper: own cgroup: %w", err)
	}
	if err := os.WriteFile(filepath.Join(self, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0o644); err != nil {
		return fmt.Errorf("helper: move into own cgroup: %w", err)
	}
	if err := enableControllers(filepath.Dir(self)); err != nil {
		return err
	}
	if err := os.MkdirAll(jobsRoot, 0o755); err != nil {
		return fmt.Errorf("helper: job cgroup root: %w", err)
	}
	return enableControllers(jobsRoot)
}

func enableControllers(dir string) error {
	if err := os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte(jobControllers), 0o644); err != nil {
		return fmt.Errorf("helper: enable controllers in %s: %w", dir, err)
	}
	return nil
}

// checkImageRef refuses an image whose registry is this host or any
// non-global address: containerd pulls as root from the host's network, so
// a pull is a request the job could aim at the machine or its LAN.
func checkImageRef(ctx context.Context, ref string) error {
	host := registryHost(ref)
	if strings.EqualFold(host, "localhost") {
		return fmt.Errorf("helper: image %q: registry %q is this host", ref, host)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !isGlobal(addr) {
			return fmt.Errorf("helper: image %q: registry address %s is not globally routable", ref, addr)
		}
		return nil
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("helper: image %q: resolve registry: %w", ref, err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("helper: image %q: registry %q has no addresses", ref, host)
	}
	for _, a := range addrs {
		if !isGlobal(a) {
			return fmt.Errorf("helper: image %q: registry %q resolves to %s, which is not globally routable", ref, host, a)
		}
	}
	return nil
}

// registryHost returns the registry host of an image reference, without its
// port, following Docker's rule: the first path component names a registry
// only if it is "localhost" or contains '.', ':' or an uppercase letter;
// otherwise the image is on Docker Hub.
func registryHost(ref string) string {
	i := strings.IndexByte(ref, '/')
	if i < 0 {
		return "docker.io"
	}
	first := ref[:i]
	if first != "localhost" && !strings.ContainsAny(first, ".:") && strings.ToLower(first) == first {
		return "docker.io"
	}
	if strings.HasPrefix(first, "[") {
		if j := strings.IndexByte(first, ']'); j > 0 {
			return first[1:j]
		}
		return first
	}
	if j := strings.LastIndexByte(first, ':'); j >= 0 {
		return first[:j]
	}
	return first
}

// nonGlobal lists the special-purpose ranges, beyond those netip.Addr's
// methods name, that Python's ipaddress module treats as not global.
var nonGlobal = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), // reserved, including 255.255.255.255
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// isGlobal reports whether addr is globally routable: not private, loopback,
// link-local, shared (100.64.0.0/10), unique-local, multicast, unspecified or
// reserved. An IPv4-mapped IPv6 address is judged as its IPv4 address.
func isGlobal(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsLoopback() || addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() || addr.IsMulticast() {
		return false
	}
	for _, p := range nonGlobal {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}
