// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

// Package warden holds the privileged half of allmyram: the code that talks to
// containerd on behalf of a runner.
package warden

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"allmyram.org/job"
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

// Container returns the container named name: a service, or Main for
// job.MainContainer. It is nil if the spec has none by that name.
func (p PodSpec) Container(name string) *runtimeapi.ContainerConfig {
	if name == mainName {
		return p.Main
	}
	for _, c := range p.Services {
		if c.GetMetadata().GetName() == name {
			return c
		}
	}
	return nil
}

var runIDPattern = regexp.MustCompile(`^r-[0-9a-f]{16}$`)

func validateContainerJob(j job.Job) error {
	if j.Target != "" {
		return fmt.Errorf("warden: cannot run target %q in a Linux container", j.Target)
	}
	return j.Validate()
}

// BuildPodSpec builds the confined pod for a run. The warden holds containerd's
// socket, so it never accepts a pod spec from the runner: every field here comes
// from the validated job or from the warden's own arguments. Only Main mounts the
// workspace, <workspaceRoot>/<runID>, which must be a real directory. Every
// container mounts HostsFile(workspaceRoot, runID), which must be a regular
// file, read-only at /etc/hosts, and gets the proxy settings. Main also
// mounts the probe, ProbeFile(workspaceRoot), read-only at ProbeMount, when
// the warden has installed one, and the run's passwd and group files,
// read-only, if the warden wrote them (see withJobAccount), and the run's
// artifacts directory, <workspaceRoot>/<runID>.artifacts, read-write at
// job.ArtifactsMount with job.ArtifactsEnv naming it, if the warden placed
// one; no service gets either. Main runs
// as runAsUID:runAsGID with no capabilities and no new privileges, so the files
// it writes belong to the runner. Container log paths are relative to the
// sandbox's logDir. A job that asks for a GPU gets cdiDevice attached to Main
// only; cdiDevice is "" when the warden has no GPU.
//
// The workspace check assumes workspaceRoot is owned by the warden's user and
// not writable by the runner (the warden moves or copies the runner's staged
// directory into it). Nobody else can then swap the entry for a symlink between this check
// and containerd's mount. The same holds for the hosts file, which the warden
// writes there itself.
func BuildPodSpec(runID string, j job.Job, cgroupParent, workspaceRoot, logDir, cdiDevice string, runAsUID, runAsGID int64) (PodSpec, error) {
	if !runIDPattern.MatchString(runID) {
		return PodSpec{}, fmt.Errorf("podspec: run id %q is not of the form r-<16 hex digits>", runID)
	}
	if err := validateContainerJob(j); err != nil {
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
	hostArtifacts, err := checkArtifactsDir(workspaceRoot, runID)
	if err != nil {
		return PodSpec{}, err
	}
	hostsFile, err := checkHostsFile(workspaceRoot, runID)
	if err != nil {
		return PodSpec{}, err
	}
	probeFile, err := checkProbeFile(workspaceRoot)
	if err != nil {
		return PodSpec{}, err
	}
	accountMounts, err := checkAccountFiles(workspaceRoot, runID)
	if err != nil {
		return PodSpec{}, err
	}
	hostsFileMount := func() *runtimeapi.Mount {
		return &runtimeapi.Mount{ContainerPath: hostsMount, HostPath: hostsFile, Readonly: true}
	}
	// Every container sends its traffic out through the proxy, except to the
	// pod itself, which the proxy refuses. 0.0.0.0 and :: are wildcard
	// listen addresses that servers also dial themselves at, such as the
	// Spanner emulator's gateway. IPv6 addresses are listed bare only:
	// Python's urllib and Node's fetch match them only in brackets ([::1]),
	// but httpx can't parse a bracketed entry and refuses to build any
	// client, so those two send http://[::1] to the proxy and are refused.
	noProxy := strings.Join(append([]string{"localhost", "127.0.0.1", "::1", "0.0.0.0", "::"},
		podNames(runID, j)[1:]...), ",") // podNames starts with localhost
	// Both spellings, the same in each: curl reads only http_proxy for http
	// URLs, and Python's clients let a lowercase variable win.
	proxyEnv := map[string]string{
		"HTTP_PROXY": ProxyURL, "http_proxy": ProxyURL,
		"HTTPS_PROXY": ProxyURL, "https_proxy": ProxyURL,
		"NO_PROXY": noProxy, "no_proxy": noProxy,
	}

	// The containers share the pod's network, so the job reaches its services
	// on localhost. Each has its own pid namespace: a service often runs as
	// root, and seeing the job's processes it could read and write the job's
	// workspace, pads and artifacts through /proc/<pid>/root, leaving
	// root-owned files the runner can't remove. Ipc stays POD because no
	// runtime under us gives a container its own: runsc runs every container
	// of a sandbox in its kernel's one IPC namespace (runsc/boot/loader.go,
	// createProcessArgs), so asking for CONTAINER would claim an isolation
	// the pod doesn't have.
	podNamespaces := &runtimeapi.NamespaceOption{
		Network: runtimeapi.NamespaceMode_POD,
		Pid:     runtimeapi.NamespaceMode_CONTAINER,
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

	for _, s := range j.Services {
		command, args := criCommand(s.Entrypoint, s.Command)
		spec.Services = append(spec.Services, &runtimeapi.ContainerConfig{
			Metadata:   &runtimeapi.ContainerMetadata{Name: s.Name},
			Image:      &runtimeapi.ImageSpec{Image: s.Image},
			Command:    command,
			Args:       args,
			WorkingDir: s.WorkingDir,
			Envs:       envList(withEnv(s.Env, proxyEnv)),
			Mounts:     []*runtimeapi.Mount{hostsFileMount()},
			LogPath:    s.Name + ".log",
			Labels:     map[string]string{LabelRunID: runID},
			Linux:      &runtimeapi.LinuxContainerConfig{SecurityContext: confined()},
		})
	}

	// The main container runs as the runner's uid, which no image's passwd
	// names, so HOME would default to the root-owned /. /tmp is writable in
	// every image; the job's own non-empty HOME wins.
	mainExtra := proxyEnv
	if hostArtifacts != "" {
		mainExtra = withEnv(proxyEnv, map[string]string{job.ArtifactsEnv: job.ArtifactsMount})
	}
	mainEnv := withEnv(j.Env, mainExtra)
	if mainEnv["HOME"] == "" { // unset or empty: an empty HOME fails the same way
		mainEnv["HOME"] = "/tmp"
	}

	mainSecurity := confined()
	mainSecurity.RunAsUser = &runtimeapi.Int64Value{Value: runAsUID}
	mainSecurity.RunAsGroup = &runtimeapi.Int64Value{Value: runAsGID}
	mainSecurity.NoNewPrivs = true
	mainSecurity.Capabilities = &runtimeapi.Capability{DropCapabilities: []string{"ALL"}}
	mounts := []*runtimeapi.Mount{{ContainerPath: workspaceMount, HostPath: hostWorkspace}}
	for i, p := range j.Pads {
		mounts = append(mounts, &runtimeapi.Mount{ContainerPath: p.Path, HostPath: hostPads[i], Readonly: p.ReadOnly})
	}
	if hostArtifacts != "" {
		mounts = append(mounts, &runtimeapi.Mount{ContainerPath: job.ArtifactsMount, HostPath: hostArtifacts})
	}
	if probeFile != "" {
		mounts = append(mounts, &runtimeapi.Mount{ContainerPath: ProbeMount, HostPath: probeFile, Readonly: true})
	}
	// Last, so it lies over a pad mounted at /etc.
	mounts = append(mounts, hostsFileMount())
	mounts = append(mounts, accountMounts...)
	mainCommand, mainArgs := criCommand(j.Entrypoint, &j.Command)
	spec.Main = &runtimeapi.ContainerConfig{
		Metadata:   &runtimeapi.ContainerMetadata{Name: mainName},
		Image:      &runtimeapi.ImageSpec{Image: j.Image},
		Command:    mainCommand,
		Args:       mainArgs,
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
// <workspaceRoot>/<runID>.pad-<name>, after checking that each is a real
// directory, not a symlink. Every pad is an entry directly in the
// warden-owned root, like the workspace, so the runner cannot swap it for a
// symlink after this check.
func checkPads(workspaceRoot, runID string, pads []job.Pad) ([]string, error) {
	if len(pads) == 0 {
		return nil, nil
	}
	root, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		return nil, fmt.Errorf("podspec: workspace root: %w", err)
	}
	hosts := make([]string, 0, len(pads))
	for _, p := range pads {
		host := filepath.Join(root, runID+job.PadEntrySeparator+p.Name)
		fi, err := os.Lstat(host)
		if err != nil {
			return nil, fmt.Errorf("podspec: pad: %w", err)
		}
		if !fi.IsDir() {
			return nil, fmt.Errorf("podspec: pad %q is not a real directory (mode %v)", host, fi.Mode().Type())
		}
		hosts = append(hosts, host)
	}
	return hosts, nil
}

// checkArtifactsDir returns <workspaceRoot>/<runID>.artifacts, the run's
// artifacts directory, after checking that it is a real directory, not a
// symlink, or "" if the run has none. Like a pad, it is an entry directly
// in the warden-owned root, so the runner cannot swap it after this check.
func checkArtifactsDir(workspaceRoot, runID string) (string, error) {
	root, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		return "", fmt.Errorf("podspec: workspace root: %w", err)
	}
	dir := filepath.Join(root, runID+job.ArtifactsStagingSuffix)
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("podspec: artifacts directory: %w", err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("podspec: artifacts directory %q is not a real directory (mode %v)", dir, fi.Mode().Type())
	}
	return dir, nil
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

// withEnv returns a new map holding env with extra laid over it.
func withEnv(env, extra map[string]string) map[string]string {
	out := make(map[string]string, len(env)+len(extra))
	maps.Copy(out, env)
	maps.Copy(out, extra)
	return out
}

// criCommand maps Compose's entrypoint and command onto CRI's Command and
// Args. CRI's Command replaces the image's entrypoint and, as in Compose,
// also drops the image's default command; Args replaces only the default
// command. An explicitly empty entrypoint runs the command itself, so the
// command becomes CRI's Command. A nil pointer keeps the image's value.
func criCommand(entrypoint, command *[]string) (criCmd, criArgs []string) {
	if command != nil {
		criArgs = *command
	}
	if entrypoint == nil {
		return nil, criArgs
	}
	if len(*entrypoint) == 0 {
		return criArgs, nil
	}
	return *entrypoint, criArgs
}
