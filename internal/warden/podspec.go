// Package warden holds the privileged half of allmyram: the code that talks to
// containerd on behalf of a runner.
package warden

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram/internal/job"
)

const (
	// RuntimeHandler is the containerd runtime that sandboxes every pod (gVisor).
	// Callers pass it to RunPodSandbox; it is never taken from a job.
	RuntimeHandler = "runsc"
	// ProxyURL is the egress proxy, the only way out of a sandbox.
	ProxyURL = "http://10.78.0.1:3128"
	// LabelRunID labels a sandbox with the run that owns it.
	LabelRunID = "allmyram.run-id"

	sandboxNamespace = "allmyram"
	mainName         = "main"
	workspaceMount   = "/workspace"
)

// PodSpec is a sandbox and the containers to start in it: Services in order, then Main.
type PodSpec struct {
	Sandbox  *runtimeapi.PodSandboxConfig
	Services []*runtimeapi.ContainerConfig
	Main     *runtimeapi.ContainerConfig
}

var runIDPattern = regexp.MustCompile(`^r-[0-9a-f]{16}$`)

// BuildPodSpec builds the confined pod for a run. The warden holds containerd's
// socket, so it never accepts a pod spec from the runner: every field here comes
// from the validated job or from the warden's own arguments. Only Main mounts the
// workspace, <workspaceRoot>/<runID>, which must be a real directory. Main runs
// as runAsUID:runAsGID with no capabilities and no new privileges, so the files
// it writes belong to the runner. Container log paths are relative to the
// sandbox's logDir. A job that asks for a GPU gets cdiDevice attached to Main
// only; cdiDevice is "" when the warden has no GPU.
//
// The workspace check assumes workspaceRoot is owned by the warden's user and
// not writable by the runner (the warden moves the runner's staged directory
// into it). Nobody else can then swap the entry for a symlink between this check
// and containerd's mount.
func BuildPodSpec(runID string, j job.Job, cgroupParent, workspaceRoot, logDir, cdiDevice string, runAsUID, runAsGID int64) (PodSpec, error) {
	if !runIDPattern.MatchString(runID) {
		return PodSpec{}, fmt.Errorf("podspec: run id %q is not of the form r-<16 hex digits>", runID)
	}
	if err := j.Validate(); err != nil {
		return PodSpec{}, err
	}
	if j.GPU && cdiDevice == "" {
		return PodSpec{}, fmt.Errorf("podspec: job asks for a GPU but none is configured")
	}
	hostWorkspace, err := checkWorkspace(workspaceRoot, runID)
	if err != nil {
		return PodSpec{}, err
	}
	hostPads, err := checkPads(workspaceRoot, runID, j.Pads)
	if err != nil {
		return PodSpec{}, err
	}

	podNamespaces := &runtimeapi.NamespaceOption{
		Network: runtimeapi.NamespaceMode_POD,
		Pid:     runtimeapi.NamespaceMode_POD,
		Ipc:     runtimeapi.NamespaceMode_POD,
	}
	confined := func() *runtimeapi.LinuxContainerSecurityContext {
		return &runtimeapi.LinuxContainerSecurityContext{NamespaceOptions: podNamespaces}
	}

	spec := PodSpec{
		Sandbox: &runtimeapi.PodSandboxConfig{
			Metadata:     &runtimeapi.PodSandboxMetadata{Name: runID, Uid: runID, Namespace: sandboxNamespace},
			Hostname:     runID,
			LogDirectory: logDir,
			Labels:       map[string]string{LabelRunID: runID},
			Linux: &runtimeapi.LinuxPodSandboxConfig{
				CgroupParent: cgroupParent,
				SecurityContext: &runtimeapi.LinuxSandboxSecurityContext{
					NamespaceOptions: podNamespaces,
				},
			},
		},
	}

	serviceNames := make([]string, 0, len(j.Services))
	for _, s := range j.Services {
		serviceNames = append(serviceNames, s.Name)
		spec.Services = append(spec.Services, &runtimeapi.ContainerConfig{
			Metadata: &runtimeapi.ContainerMetadata{Name: s.Name},
			Image:    &runtimeapi.ImageSpec{Image: s.Image},
			Command:  s.Command,
			Envs:     envList(s.Env),
			LogPath:  s.Name + ".log",
			Labels:   map[string]string{LabelRunID: runID},
			Linux:    &runtimeapi.LinuxContainerConfig{SecurityContext: confined()},
		})
	}

	noProxy := strings.Join(append([]string{"localhost", "127.0.0.1", "::1"}, serviceNames...), ",")
	// The main container runs as the runner's uid, which no image's passwd
	// names, so HOME would default to the root-owned /. /tmp is writable in
	// every image; the job's own non-empty HOME wins.
	mainEnv := map[string]string{}
	for k, v := range j.Env {
		mainEnv[k] = v
	}
	if mainEnv["HOME"] == "" { // unset or empty: an empty HOME fails the same way
		mainEnv["HOME"] = "/tmp"
	}
	mainEnv["HTTP_PROXY"] = ProxyURL
	mainEnv["HTTPS_PROXY"] = ProxyURL
	mainEnv["NO_PROXY"] = noProxy

	mainSecurity := confined()
	mainSecurity.RunAsUser = &runtimeapi.Int64Value{Value: runAsUID}
	mainSecurity.RunAsGroup = &runtimeapi.Int64Value{Value: runAsGID}
	mainSecurity.NoNewPrivs = true
	mainSecurity.Capabilities = &runtimeapi.Capability{DropCapabilities: []string{"ALL"}}
	mounts := []*runtimeapi.Mount{{ContainerPath: workspaceMount, HostPath: hostWorkspace}}
	for i, p := range j.Pads {
		mounts = append(mounts, &runtimeapi.Mount{ContainerPath: p.Path, HostPath: hostPads[i], Readonly: p.ReadOnly})
	}
	spec.Main = &runtimeapi.ContainerConfig{
		Metadata:   &runtimeapi.ContainerMetadata{Name: mainName},
		Image:      &runtimeapi.ImageSpec{Image: j.Image},
		Command:    j.Command,
		WorkingDir: path.Join(workspaceMount, j.WorkingDir),
		Envs:       envList(mainEnv),
		Mounts:     mounts,
		LogPath:    mainName + ".log",
		Labels:     map[string]string{LabelRunID: runID},
		Linux:      &runtimeapi.LinuxContainerConfig{SecurityContext: mainSecurity},
	}
	if j.GPU {
		spec.Main.CDIDevices = []*runtimeapi.CDIDevice{{Name: cdiDevice}}
	}
	return spec, nil
}

// checkWorkspace returns <workspaceRoot>/<runID> after checking that the root
// resolves to a directory and the entry itself is a real directory, not a symlink.
func checkWorkspace(workspaceRoot, runID string) (string, error) {
	root, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		return "", fmt.Errorf("podspec: workspace root: %w", err)
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("podspec: workspace root %q is not a directory", workspaceRoot)
	}
	workspace := filepath.Join(root, runID)
	fi, err := os.Lstat(workspace)
	if err != nil {
		return "", fmt.Errorf("podspec: workspace: %w", err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("podspec: workspace %q is not a real directory (mode %v)", workspace, fi.Mode().Type())
	}
	return workspace, nil
}

// checkPads returns the host path of each pad, in pad order, from
// <workspaceRoot>/<runID>.pads/<name>, after checking that the pads directory
// and every pad in it is a real directory, not a symlink. A job without pads
// needs no pads directory and gets none checked.
func checkPads(workspaceRoot, runID string, pads []job.Pad) ([]string, error) {
	if len(pads) == 0 {
		return nil, nil
	}
	root, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		return nil, fmt.Errorf("podspec: workspace root: %w", err)
	}
	dir := filepath.Join(root, runID+".pads")
	if err := checkRealDir(dir); err != nil {
		return nil, fmt.Errorf("podspec: pads: %w", err)
	}
	hosts := make([]string, 0, len(pads))
	for _, p := range pads {
		host := filepath.Join(dir, p.Name)
		if err := checkRealDir(host); err != nil {
			return nil, fmt.Errorf("podspec: pad %q: %w", p.Name, err)
		}
		hosts = append(hosts, host)
	}
	return hosts, nil
}

// checkRealDir fails unless path is a directory itself, not a symlink to one.
func checkRealDir(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%q is not a real directory (mode %v)", path, fi.Mode().Type())
	}
	return nil
}

// envList turns a map into CRI env entries in a stable order.
func envList(env map[string]string) []*runtimeapi.KeyValue {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]*runtimeapi.KeyValue, 0, len(keys))
	for _, k := range keys {
		out = append(out, &runtimeapi.KeyValue{Key: k, Value: []byte(env[k])})
	}
	return out
}
