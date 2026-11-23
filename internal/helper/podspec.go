// Package helper holds the privileged half of allmyram: the code that talks to
// containerd on behalf of a runner.
package helper

import (
	"fmt"
	"path"
	"path/filepath"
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

// BuildPodSpec builds the confined pod for a run. The helper holds containerd's
// socket, so it never accepts a pod spec from the runner: every field here comes
// from the validated job or from the helper's own arguments. Only Main mounts the
// workspace, which must resolve to a directory strictly inside workspaceRoot;
// Main runs as runAsUID:runAsGID so the files it writes belong to the runner.
// Container log paths are relative to the sandbox's logDir.
func BuildPodSpec(runID string, j job.Job, cgroupParent, workspace, workspaceRoot, logDir string, runAsUID, runAsGID int64) (PodSpec, error) {
	if err := j.Validate(); err != nil {
		return PodSpec{}, err
	}
	hostWorkspace, err := resolveWorkspace(workspace, workspaceRoot)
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
	mainEnv := map[string]string{}
	for k, v := range j.Env {
		mainEnv[k] = v
	}
	mainEnv["HTTP_PROXY"] = ProxyURL
	mainEnv["HTTPS_PROXY"] = ProxyURL
	mainEnv["NO_PROXY"] = noProxy

	mainSecurity := confined()
	mainSecurity.RunAsUser = &runtimeapi.Int64Value{Value: runAsUID}
	mainSecurity.RunAsGroup = &runtimeapi.Int64Value{Value: runAsGID}
	spec.Main = &runtimeapi.ContainerConfig{
		Metadata:   &runtimeapi.ContainerMetadata{Name: mainName},
		Image:      &runtimeapi.ImageSpec{Image: j.Image},
		Command:    j.Command,
		WorkingDir: path.Join(workspaceMount, j.WorkingDir),
		Envs:       envList(mainEnv),
		Mounts:     []*runtimeapi.Mount{{ContainerPath: workspaceMount, HostPath: hostWorkspace}},
		LogPath:    mainName + ".log",
		Labels:     map[string]string{LabelRunID: runID},
		Linux:      &runtimeapi.LinuxContainerConfig{SecurityContext: mainSecurity},
	}
	return spec, nil
}

// resolveWorkspace returns the symlink-free path of workspace, or an error unless
// it is a directory strictly inside workspaceRoot. The resolved path is what gets
// mounted, so a symlink swapped in later cannot redirect the mount.
func resolveWorkspace(workspace, workspaceRoot string) (string, error) {
	root, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		return "", fmt.Errorf("podspec: workspace root: %w", err)
	}
	ws, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", fmt.Errorf("podspec: workspace: %w", err)
	}
	rel, err := filepath.Rel(root, ws)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("podspec: workspace %q is not inside workspace root %q", workspace, workspaceRoot)
	}
	return ws, nil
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
