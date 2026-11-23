package job

import (
	"regexp"
	"testing"
)

func TestValidateRejects(t *testing.T) {
	ok := Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: Limits{MemoryBytes: 256 << 20, CPUMillis: 1000, Pids: 512}}
	cases := map[string]func(*Job){
		"empty image":        func(j *Job) { j.Image = "" },
		"empty command":      func(j *Job) { j.Command = nil },
		"zero memory":        func(j *Job) { j.Limits.MemoryBytes = 0 },
		"zero pids":          func(j *Job) { j.Limits.Pids = 0 },
		"absolute workdir":   func(j *Job) { j.WorkingDir = "/etc" },
		"escaping workdir":   func(j *Job) { j.WorkingDir = "../x" },
		"bad service name":   func(j *Job) { j.Services = []Service{{Name: "Bad_Name", Image: "x"}} },
		"duplicate service":  func(j *Job) { j.Services = []Service{{Name: "db", Image: "x"}, {Name: "db", Image: "y"}} },
		"proxy env override": func(j *Job) { j.Env = map[string]string{"HTTPS_PROXY": "http://evil"} },
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid job rejected: %v", err)
	}
	for name, mutate := range cases {
		j := ok
		mutate(&j)
		if j.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestContentHashStableAndSensitive(t *testing.T) {
	j := Job{Image: "a", Command: []string{"x"}, Env: map[string]string{"B": "2", "A": "1"}}
	k := Job{Image: "a", Command: []string{"x"}, Env: map[string]string{"A": "1", "B": "2"}}
	if j.ContentHash("s1") != k.ContentHash("s1") {
		t.Error("map order changed the hash")
	}
	if j.ContentHash("s1") == j.ContentHash("s2") {
		t.Error("snapshot not in hash")
	}
}

func TestNewRunID(t *testing.T) {
	re := regexp.MustCompile(`^r-[0-9a-f]{16}$`)
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id := NewRunID()
		if !re.MatchString(id) || seen[id] {
			t.Fatalf("bad or repeated id %q", id)
		}
		seen[id] = true
	}
}
