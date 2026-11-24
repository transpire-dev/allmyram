package job

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestValidateRejects(t *testing.T) {
	ok := Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: Limits{MemoryBytes: 256 << 20, CPUMillis: 1000, Pids: 512}}
	cases := map[string]func(*Job){
		"empty image":           func(j *Job) { j.Image = "" },
		"empty command":         func(j *Job) { j.Command = nil },
		"zero memory":           func(j *Job) { j.Limits.MemoryBytes = 0 },
		"zero pids":             func(j *Job) { j.Limits.Pids = 0 },
		"absolute workdir":      func(j *Job) { j.WorkingDir = "/etc" },
		"escaping workdir":      func(j *Job) { j.WorkingDir = "../x" },
		"bad service name":      func(j *Job) { j.Services = []Service{{Name: "Bad_Name", Image: "x"}} },
		"reserved service name": func(j *Job) { j.Services = []Service{{Name: "main", Image: "x"}} },
		"duplicate service":     func(j *Job) { j.Services = []Service{{Name: "db", Image: "x"}, {Name: "db", Image: "y"}} },
		"proxy env override":    func(j *Job) { j.Env = map[string]string{"HTTPS_PROXY": "http://evil"} },
		"zero cpu":              func(j *Job) { j.Limits.CPUMillis = 0 },
		"cpu below kernel min":  func(j *Job) { j.Limits.CPUMillis = 9 },
		"service no image":      func(j *Job) { j.Services = []Service{{Name: "db"}} },
		"service proxy env": func(j *Job) {
			j.Services = []Service{{Name: "db", Image: "x", Env: map[string]string{"HTTPS_PROXY": "http://evil"}}}
		},
		"lowercase proxy env": func(j *Job) { j.Env = map[string]string{"https_proxy": "http://evil"} },
		"negative time limit": func(j *Job) { j.TimeLimit = -time.Second },
		"port too high":       func(j *Job) { j.Services = []Service{{Name: "db", Image: "x", ReadyTCPPort: 65536}} },
		"negative port":       func(j *Job) { j.Services = []Service{{Name: "db", Image: "x", ReadyTCPPort: -1}} },
		// Nothing waits on the port yet, so the main container would race
		// a service it believes is ready.
		"ready port before readiness exists": func(j *Job) { j.Services = []Service{{Name: "db", Image: "x", ReadyTCPPort: 5432}} },
		"empty env key":                      func(j *Job) { j.Env = map[string]string{"": "v"} },
		"env key with equals":                func(j *Job) { j.Env = map[string]string{"A=B": "v"} },
		"service empty env key":              func(j *Job) { j.Services = []Service{{Name: "db", Image: "x", Env: map[string]string{"": "v"}}} },
		"service env equals": func(j *Job) {
			j.Services = []Service{{Name: "db", Image: "x", Env: map[string]string{"A=B": "v"}}}
		},
		"empty command[0]": func(j *Job) { j.Command = []string{""} },
		"empty service command[0]": func(j *Job) {
			j.Services = []Service{{Name: "db", Image: "x", Command: []string{"", "arg"}}}
		},
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid job rejected: %v", err)
	}
	withService := ok
	withService.Services = []Service{{Name: "db", Image: "x"}}
	if err := withService.Validate(); err != nil {
		t.Fatalf("job with a service and no ready port rejected: %v", err)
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
	c := j
	c.Command = []string{"y"}
	if c.ContentHash("s1") == j.ContentHash("s1") {
		t.Error("command not in hash")
	}
	m := j
	m.Limits.MemoryBytes = 1
	if m.ContentHash("s1") == j.ContentHash("s1") {
		t.Error("memory limit not in hash")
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

func TestJSONRoundTripWithDurationString(t *testing.T) {
	j := Job{Image: "a", Command: []string{"x"}, TimeLimit: 2 * time.Hour,
		Limits:   Limits{MemoryBytes: 1, CPUMillis: 2, Pids: 3},
		Services: []Service{{Name: "db", Image: "pg", ReadyTCPPort: 5432}}}
	b, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"time_limit":"2h0m0s"`) {
		t.Errorf("duration not a string: %s", b)
	}
	var back Job
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(j, back) {
		t.Errorf("round trip changed job: %+v vs %+v", j, back)
	}
	if err := json.Unmarshal([]byte(`{"time_limit":"soon"}`), &back); err == nil {
		t.Error("bad duration accepted")
	}
}

func TestGPURoundTrip(t *testing.T) {
	j := Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: Limits{MemoryBytes: 1 << 20, CPUMillis: 100, Pids: 10}, GPU: true}
	b, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"gpu":true`) {
		t.Fatalf("wire form %s lacks gpu", b)
	}
	var back Job
	if err := json.Unmarshal(b, &back); err != nil || !back.GPU {
		t.Fatalf("round trip: err %v, GPU %v", err, back.GPU)
	}
}

func TestNoGPUOmittedFromWireAndHash(t *testing.T) {
	j := Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: Limits{MemoryBytes: 1 << 20, CPUMillis: 100, Pids: 10}}
	b, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "gpu") {
		t.Fatalf("a job without a GPU mentions gpu on the wire: %s", b)
	}
	g := j
	g.GPU = true
	if j.ContentHash("abc") == g.ContentHash("abc") {
		t.Fatal("asking for a GPU does not change the content hash")
	}
}
