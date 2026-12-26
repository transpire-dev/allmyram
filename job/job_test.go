// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package job

import (
	"encoding/json"
	"math"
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
		"empty image":             func(j *Job) { j.Image = "" },
		"empty command":           func(j *Job) { j.Command = nil },
		"zero memory":             func(j *Job) { j.Limits.MemoryBytes = 0 },
		"zero pids":               func(j *Job) { j.Limits.Pids = 0 },
		"absolute workdir":        func(j *Job) { j.WorkingDir = "/etc" },
		"escaping workdir":        func(j *Job) { j.WorkingDir = "../x" },
		"dot workdir":             func(j *Job) { j.WorkingDir = "." },
		"unclean workdir":         func(j *Job) { j.WorkingDir = "./sub/" },
		"workdir through ..":      func(j *Job) { j.WorkingDir = "nonexistent/.." },
		"bad service name":        func(j *Job) { j.Services = []Service{{Name: "Bad_Name", Image: "x"}} },
		"reserved service name":   func(j *Job) { j.Services = []Service{{Name: "main", Image: "x"}} },
		"service named localhost": func(j *Job) { j.Services = []Service{{Name: "localhost", Image: "x"}} },
		"duplicate service":       func(j *Job) { j.Services = []Service{{Name: "db", Image: "x"}, {Name: "db", Image: "y"}} },
		"proxy env override":      func(j *Job) { j.Env = map[string]string{"HTTPS_PROXY": "http://evil"} },
		"zero cpu":                func(j *Job) { j.Limits.CPUMillis = 0 },
		"cpu below kernel min":    func(j *Job) { j.Limits.CPUMillis = 9 },
		"service no image":        func(j *Job) { j.Services = []Service{{Name: "db"}} },
		"service proxy env": func(j *Job) {
			j.Services = []Service{{Name: "db", Image: "x", Env: map[string]string{"HTTPS_PROXY": "http://evil"}}}
		},
		"lowercase proxy env":   func(j *Job) { j.Env = map[string]string{"https_proxy": "http://evil"} },
		"negative time limit":   func(j *Job) { j.TimeLimit = -time.Second },
		"empty env key":         func(j *Job) { j.Env = map[string]string{"": "v"} },
		"env key with equals":   func(j *Job) { j.Env = map[string]string{"A=B": "v"} },
		"service empty env key": func(j *Job) { j.Services = []Service{{Name: "db", Image: "x", Env: map[string]string{"": "v"}}} },
		"service env equals": func(j *Job) {
			j.Services = []Service{{Name: "db", Image: "x", Env: map[string]string{"A=B": "v"}}}
		},
		"empty command[0]": func(j *Job) { j.Command = []string{""} },
		"empty service command[0]": func(j *Job) {
			j.Services = []Service{{Name: "db", Image: "x", Command: &[]string{"", "arg"}}}
		},
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid job rejected: %v", err)
	}
	withService := ok
	withService.Services = []Service{{Name: "db", Image: "x"}}
	if err := withService.Validate(); err != nil {
		t.Fatalf("job with a service rejected: %v", err)
	}
	for name, mutate := range cases {
		j := ok
		mutate(&j)
		if j.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestValidateLimitBounds(t *testing.T) {
	base := Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: Limits{MemoryBytes: 256 << 20, CPUMillis: 1000, Pids: 512}}
	for name, c := range map[string]struct {
		set     func(*Limits)
		wantErr string // "" accepts
	}{
		"memory at max":   {func(l *Limits) { l.MemoryBytes = MaxMemoryBytes }, ""},
		"memory over max": {func(l *Limits) { l.MemoryBytes = MaxMemoryBytes + 1 }, "memory limit 1125899906842625 bytes is above the maximum of 1125899906842624 (1 PiB)"},
		"cpu at max":      {func(l *Limits) { l.CPUMillis = MaxCPUMillis }, ""},
		"cpu over max":    {func(l *Limits) { l.CPUMillis = MaxCPUMillis + 1 }, "cpu limit 100000001 millicores is above the maximum of 100000000 (100000 CPUs)"},
		// The report's input: millicores whose microseconds overflow int64.
		"cpu overflowing micros": {func(l *Limits) { l.CPUMillis = math.MaxInt64/1000 + 1 }, "cpu limit 9223372036854776 millicores is above the maximum"},
		"pids at max":            {func(l *Limits) { l.Pids = MaxPids }, ""},
		"pids over max":          {func(l *Limits) { l.Pids = MaxPids + 1 }, "pids limit 4194305 is above the maximum of 4194304"},
	} {
		j := base
		c.set(&j.Limits)
		err := j.Validate()
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s: rejected: %v", name, err)
		case c.wantErr != "" && err == nil:
			t.Errorf("%s: accepted", name)
		case c.wantErr != "" && !strings.Contains(err.Error(), c.wantErr):
			t.Errorf("%s: err = %v, want it to contain %q", name, err, c.wantErr)
		}
		if lerr := j.Limits.Validate(); (lerr == nil) != (c.wantErr == "") {
			t.Errorf("%s: Limits.Validate() = %v, Job.Validate() = %v; want them to agree", name, lerr, err)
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
		Services: []Service{{Name: "db", Image: "pg"}}}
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

func padJob(pads ...Pad) Job {
	return Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: Limits{MemoryBytes: 256 << 20, CPUMillis: 1000, Pids: 512}, Pads: pads}
}

func TestValidatePads(t *testing.T) {
	base := Pad{Name: "cache", Scope: PadRepo, Path: "/root/.cache"}
	with := func(mutate func(*Pad)) Pad {
		p := base
		mutate(&p)
		return p
	}
	accepted := map[string][]Pad{
		"repo pad":        {base},
		"global pad":      {with(func(p *Pad) { p.Scope = PadGlobal })},
		"read only":       {with(func(p *Pad) { p.ReadOnly = true })},
		"fresh":           {with(func(p *Pad) { p.Fresh = true })},
		"soft max":        {with(func(p *Pad) { p.SoftMaxBytes = 1 << 30 })},
		"workspace-cache": {with(func(p *Pad) { p.Path = "/workspace-cache" })},
		"tmpcache":        {with(func(p *Pad) { p.Path = "/tmpcache" })},
		"under tmp":       {with(func(p *Pad) { p.Path = "/tmp/x" })},
		"63 char name":    {with(func(p *Pad) { p.Name = strings.Repeat("a", 63) })},
		"siblings":        {base, {Name: "other", Scope: PadGlobal, Path: "/root/.cache2"}},
	}
	for name, pads := range accepted {
		if err := padJob(pads...).Validate(); err != nil {
			t.Errorf("%s: rejected: %v", name, err)
		}
	}

	nine := make([]Pad, 9)
	for i := range nine {
		nine[i] = Pad{Name: "p" + string(rune('a'+i)), Scope: PadRepo, Path: "/pad/" + string(rune('a'+i))}
	}
	eight := nine[:8]
	if err := padJob(eight...).Validate(); err != nil {
		t.Errorf("eight pads rejected: %v", err)
	}

	// Each refusal names the pad it is about.
	refused := map[string]struct {
		pads []Pad
		want string
	}{
		"empty name":     {[]Pad{with(func(p *Pad) { p.Name = "" })}, `""`},
		"uppercase name": {[]Pad{with(func(p *Pad) { p.Name = "Uv" })}, `"Uv"`},
		"leading dash":   {[]Pad{with(func(p *Pad) { p.Name = "-x" })}, `"-x"`},
		"64 char name":   {[]Pad{with(func(p *Pad) { p.Name = strings.Repeat("a", 64) })}, "is not a DNS label"},
		"unknown scope":  {[]Pad{with(func(p *Pad) { p.Scope = "org" })}, `"cache"`},
		"nine pads":      {nine, "9 pads"},
		"duplicate name across scopes": {[]Pad{base,
			with(func(p *Pad) { p.Scope = PadGlobal; p.Path = "/other" })}, `"cache"`},
		"relative path":   {[]Pad{with(func(p *Pad) { p.Path = "relative" })}, `"cache"`},
		"unclean path":    {[]Pad{with(func(p *Pad) { p.Path = "/a/../b" })}, `"cache"`},
		"root":            {[]Pad{with(func(p *Pad) { p.Path = "/" })}, `"cache"`},
		"tmp":             {[]Pad{with(func(p *Pad) { p.Path = "/tmp" })}, `"cache"`},
		"workspace":       {[]Pad{with(func(p *Pad) { p.Path = "/workspace" })}, `"cache"`},
		"under workspace": {[]Pad{with(func(p *Pad) { p.Path = "/workspace/x" })}, `"cache"`},
		"under proc":      {[]Pad{with(func(p *Pad) { p.Path = "/proc/x" })}, `"cache"`},
		"sys":             {[]Pad{with(func(p *Pad) { p.Path = "/sys" })}, `"cache"`},
		"under dev":       {[]Pad{with(func(p *Pad) { p.Path = "/dev/shm" })}, `"cache"`},
		"nested pads": {[]Pad{with(func(p *Pad) { p.Name = "outer"; p.Path = "/a" }),
			with(func(p *Pad) { p.Name = "inner"; p.Path = "/a/b" })}, `"inner"`},
		"equal paths": {[]Pad{with(func(p *Pad) { p.Name = "one"; p.Path = "/a" }),
			with(func(p *Pad) { p.Name = "two"; p.Path = "/a" })}, `"two"`},
		"fresh and read only": {[]Pad{with(func(p *Pad) { p.Fresh = true; p.ReadOnly = true })}, `"cache"`},
		"negative soft max":   {[]Pad{with(func(p *Pad) { p.SoftMaxBytes = -1 })}, `"cache"`},
	}
	for name, c := range refused {
		err := padJob(c.pads...).Validate()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q does not mention %s", name, err, c.want)
		}
	}
}

func TestPadsSurviveJSON(t *testing.T) {
	j := padJob(
		Pad{Name: "go-mod", Scope: PadGlobal, Path: "/root/go/pkg/mod", ReadOnly: true},
		Pad{Name: "build", Scope: PadRepo, Path: "/root/.cache/go-build", Fresh: true, SoftMaxBytes: 1 << 30},
	)
	b, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	var back Job
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(j, back) {
		t.Errorf("round trip changed job: %+v vs %+v", j, back)
	}
	other := j
	other.Pads = []Pad{j.Pads[0], j.Pads[1]}
	other.Pads[1].Path = "/root/.cache/other"
	if j.ContentHash("s") == other.ContentHash("s") {
		t.Error("a differing pad does not change the content hash")
	}
	if strings.Contains(mustMarshal(t, padJob()), "pads") {
		t.Error("a job without pads mentions pads on the wire")
	}
}

func mustMarshal(t *testing.T, j Job) string {
	t.Helper()
	b, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestValidBranch(t *testing.T) {
	for _, ok := range []string{"", "main", "feat/x", strings.Repeat("a", 255), strings.Repeat("é", 127)} {
		if err := ValidBranch(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for name, bad := range map[string]string{
		"256 bytes":            strings.Repeat("a", 256),
		"NUL":                  "a\x00b",
		"newline":              "a\nb",
		"DEL":                  "a\x7fb",
		"C1 control":           "a\u0085b",
		"256 bytes, 128 runes": strings.Repeat("é", 128),
	} {
		if ValidBranch(bad) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// composeJob is a valid job with two services, for the Compose-shaped checks.
func composeJob() Job {
	return Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: Limits{MemoryBytes: 256 << 20, CPUMillis: 1000, Pids: 512},
		Services: []Service{
			{Name: "a", Image: "x", Healthcheck: &Healthcheck{Test: []string{"CMD", "true"},
				Interval: time.Second, Timeout: time.Second, StartInterval: time.Second, Retries: 1}},
			{Name: "b", Image: "x"},
		}}
}

// checkRefusals runs each mutation on composeJob and expects an error
// containing the given text.
func checkRefusals(t *testing.T, cases map[string]struct {
	mutate func(*Job)
	want   string
}) {
	t.Helper()
	if err := composeJob().Validate(); err != nil {
		t.Fatalf("base job rejected: %v", err)
	}
	for name, c := range cases {
		j := composeJob()
		c.mutate(&j)
		err := j.Validate()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q does not mention %q", name, err, c.want)
		}
	}
}

// checkAccepted runs each mutation on composeJob and expects no error.
func checkAccepted(t *testing.T, cases map[string]func(*Job)) {
	t.Helper()
	for name, mutate := range cases {
		j := composeJob()
		mutate(&j)
		if err := j.Validate(); err != nil {
			t.Errorf("%s: rejected: %v", name, err)
		}
	}
}

type refusal = struct {
	mutate func(*Job)
	want   string
}

func TestValidateDependsOn(t *testing.T) {
	checkAccepted(t, map[string]func(*Job){
		"service started": func(j *Job) { j.Services[1].DependsOn = []Dependency{{"a", ServiceStarted}} },
		"service healthy": func(j *Job) { j.Services[1].DependsOn = []Dependency{{"a", ServiceHealthy}} },
		"job on both": func(j *Job) {
			j.DependsOn = []Dependency{{"a", ServiceHealthy}, {"b", ServiceStarted}}
		},
	})
	checkRefusals(t, map[string]refusal{
		"unknown":         {func(j *Job) { j.Services[1].DependsOn = []Dependency{{"nope", ServiceStarted}} }, `depends on unknown service "nope"`},
		"job on unknown":  {func(j *Job) { j.DependsOn = []Dependency{{"nope", ServiceStarted}} }, `depends on unknown service "nope"`},
		"service on main": {func(j *Job) { j.Services[1].DependsOn = []Dependency{{MainContainer, ServiceStarted}} }, `depends on unknown service "main"`},
		"cycle": {func(j *Job) {
			j.Services[0].DependsOn = []Dependency{{"b", ServiceStarted}}
			j.Services[1].DependsOn = []Dependency{{"a", ServiceStarted}}
		}, "dependency cycle"},
		"self":                  {func(j *Job) { j.Services[1].DependsOn = []Dependency{{"b", ServiceStarted}} }, "dependency cycle"},
		"healthy, no check":     {func(j *Job) { j.Services[0].DependsOn = []Dependency{{"b", ServiceHealthy}} }, "has no healthcheck"},
		"job healthy, no check": {func(j *Job) { j.DependsOn = []Dependency{{"b", ServiceHealthy}} }, "has no healthcheck"},
		"unknown condition": {func(j *Job) {
			j.Services[1].DependsOn = []Dependency{{"a", "service_completed_successfully"}}
		}, "service_completed_successfully"},
		"duplicate": {func(j *Job) {
			j.Services[1].DependsOn = []Dependency{{"a", ServiceStarted}, {"a", ServiceHealthy}}
		}, `"a" more than once`},
	})
}

// The cycle message names only the services in the cycle, not the path
// the search took to reach it.
func TestDependencyCycleMessage(t *testing.T) {
	j := composeJob()
	j.Services = append(j.Services, Service{Name: "c", Image: "x"})
	j.Services[0].DependsOn = []Dependency{{"b", ServiceStarted}} // a, outside the cycle
	j.Services[1].DependsOn = []Dependency{{"c", ServiceStarted}}
	j.Services[2].DependsOn = []Dependency{{"b", ServiceStarted}}
	want := "job: dependency cycle: b -> c -> b"
	if err := j.Validate(); err == nil || err.Error() != want {
		t.Errorf("Validate() = %v, want %q", err, want)
	}
}

func TestValidateHealthcheck(t *testing.T) {
	hc := func(mutate func(*Healthcheck)) func(*Job) {
		return func(j *Job) { mutate(j.Services[0].Healthcheck) }
	}
	checkAccepted(t, map[string]func(*Job){
		"CMD with args":    hc(func(h *Healthcheck) { h.Test = []string{"CMD", "pg_isready", "-U", "x"} }),
		"CMD-SHELL":        hc(func(h *Healthcheck) { h.Test = []string{"CMD-SHELL", "pg_isready || exit 1"} }),
		"start period":     hc(func(h *Healthcheck) { h.StartPeriod = time.Minute }),
		"several retries":  hc(func(h *Healthcheck) { h.Retries = 5 }),
		"zero start delay": hc(func(h *Healthcheck) { h.StartPeriod = 0 }),
	})
	checkRefusals(t, map[string]refusal{
		"empty test":           {hc(func(h *Healthcheck) { h.Test = nil }), "test"},
		"NONE":                 {hc(func(h *Healthcheck) { h.Test = []string{"NONE"} }), "test"},
		"bare command":         {hc(func(h *Healthcheck) { h.Test = []string{"pg_isready"} }), "test"},
		"CMD alone":            {hc(func(h *Healthcheck) { h.Test = []string{"CMD"} }), "test"},
		"CMD empty argv[0]":    {hc(func(h *Healthcheck) { h.Test = []string{"CMD", ""} }), "test"},
		"CMD-SHELL alone":      {hc(func(h *Healthcheck) { h.Test = []string{"CMD-SHELL"} }), "test"},
		"CMD-SHELL two args":   {hc(func(h *Healthcheck) { h.Test = []string{"CMD-SHELL", "a", "b"} }), "test"},
		"CMD-SHELL empty":      {hc(func(h *Healthcheck) { h.Test = []string{"CMD-SHELL", ""} }), "test"},
		"zero interval":        {hc(func(h *Healthcheck) { h.Interval = 0 }), "interval"},
		"zero timeout":         {hc(func(h *Healthcheck) { h.Timeout = 0 }), "timeout"},
		"zero start interval":  {hc(func(h *Healthcheck) { h.StartInterval = 0 }), "start_interval"},
		"negative start delay": {hc(func(h *Healthcheck) { h.StartPeriod = -time.Second }), "start_period"},
		"zero retries":         {hc(func(h *Healthcheck) { h.Retries = 0 }), "retries"},
	})
}

func TestValidateNames(t *testing.T) {
	checkAccepted(t, map[string]func(*Job){
		"dotted alias":      func(j *Job) { j.Services[0].Aliases = []string{"db.internal", "Postgres-1"} },
		"alias is own name": func(j *Job) { j.Services[0].Aliases = []string{"a"} },
		"job alias":         func(j *Job) { j.Aliases = []string{"app"} },
		"63 char label":     func(j *Job) { j.Aliases = []string{strings.Repeat("x", 63)} },
		"253 byte name":     func(j *Job) { j.Aliases = []string{strings.Repeat(strings.Repeat("x", 62)+".", 4) + "x"} },
	})
	checkRefusals(t, map[string]refusal{
		"space":              {func(j *Job) { j.Services[0].Aliases = []string{"a b"} }, `"a b"`},
		"hosts injection":    {func(j *Job) { j.Services[0].Aliases = []string{"x\n1.2.3.4 evil"} }, "not a valid hostname"},
		"comma":              {func(j *Job) { j.Aliases = []string{"a,b"} }, `"a,b"`},
		"hash":               {func(j *Job) { j.Aliases = []string{"a#b"} }, `"a#b"`},
		"empty":              {func(j *Job) { j.Aliases = []string{""} }, "not a valid hostname"},
		"other service name": {func(j *Job) { j.Services[0].Aliases = []string{"b"} }, `"b"`},
		"job takes service":  {func(j *Job) { j.Aliases = []string{"a"} }, `"a"`},
		"other alias":        {func(j *Job) { j.Services[0].Aliases = []string{"db"}; j.Services[1].Aliases = []string{"db"} }, `"db"`},
		"other alias, case":  {func(j *Job) { j.Services[0].Aliases = []string{"db"}; j.Aliases = []string{"DB"} }, `"DB"`},
		"localhost":          {func(j *Job) { j.Services[0].Aliases = []string{"localhost"} }, `"localhost"`},
		"LOCALHOST":          {func(j *Job) { j.Aliases = []string{"LOCALHOST"} }, `"LOCALHOST"`},
	})
}

func TestValidHostname(t *testing.T) {
	for _, ok := range []string{"a", "db", "db.internal", "A-1", "1.2.3.4", strings.Repeat("x", 63)} {
		if !ValidHostname(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "a b", "a,b", "a#b", "a_b", "-a", "a-", "a..b", ".a", "a.",
		strings.Repeat("x", 64), strings.Repeat(strings.Repeat("x", 63)+".", 4) + "x", "é"} {
		if ValidHostname(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestValidateEntrypoint(t *testing.T) {
	empty := func() *[]string { return &[]string{} }
	checkAccepted(t, map[string]func(*Job){
		"job empty entrypoint runs command":    func(j *Job) { j.Entrypoint = empty() },
		"job entrypoint":                       func(j *Job) { j.Entrypoint = &[]string{"/bin/sh", "-c"} },
		"job entrypoint with empty first arg":  func(j *Job) { j.Entrypoint = &[]string{"echo"}; j.Command = []string{""} },
		"service empty entrypoint and command": func(j *Job) { j.Services[1].Entrypoint = empty(); j.Services[1].Command = &[]string{"redis-server"} },
		"service entrypoint, no command":       func(j *Job) { j.Services[1].Entrypoint = &[]string{"redis-server"} },
		"service entrypoint, cleared command":  func(j *Job) { j.Services[1].Entrypoint = &[]string{"redis-server"}; j.Services[1].Command = empty() },
		"service entrypoint, empty first arg":  func(j *Job) { j.Services[1].Entrypoint = &[]string{"echo"}; j.Services[1].Command = &[]string{""} },
		"service working dir":                  func(j *Job) { j.Services[1].WorkingDir = "/srv/app" },
	})
	checkRefusals(t, map[string]refusal{
		"job empty entrypoint and command":      {func(j *Job) { j.Entrypoint = empty(); j.Command = nil }, "command is empty"},
		"job entrypoint[0] empty":               {func(j *Job) { j.Entrypoint = &[]string{""} }, "entrypoint[0] is empty"},
		"service empty entrypoint, nil command": {func(j *Job) { j.Services[1].Entrypoint = empty() }, `service "b"`},
		"service empty entrypoint and command": {func(j *Job) {
			j.Services[1].Entrypoint = empty()
			j.Services[1].Command = empty()
		}, `service "b"`},
		// CRI can't say "the image's entrypoint with no arguments": containerd
		// would run the image's default command instead.
		"service cleared command, image entrypoint": {func(j *Job) { j.Services[1].Command = empty() },
			`service "b" has an empty command and no entrypoint; CRI would run the image's default command`},
		"service entrypoint[0] empty":        {func(j *Job) { j.Services[1].Entrypoint = &[]string{"", "x"} }, "entrypoint[0] is empty"},
		"service relative working dir":       {func(j *Job) { j.Services[1].WorkingDir = "srv" }, "working_dir"},
		"service unclean working dir":        {func(j *Job) { j.Services[1].WorkingDir = "/srv/../etc" }, "working_dir"},
		"service trailing slash working dir": {func(j *Job) { j.Services[1].WorkingDir = "/srv/" }, "working_dir"},
	})
}

func TestJSONRoundTrip(t *testing.T) {
	j := composeJob()
	j.Entrypoint = &[]string{}
	j.DependsOn = []Dependency{{"a", ServiceHealthy}, {"b", ServiceStarted}}
	j.Aliases = []string{"app"}
	j.Services[0].Healthcheck = &Healthcheck{Test: []string{"CMD-SHELL", "pg_isready"},
		Interval: 30 * time.Second, Timeout: 5 * time.Second, StartPeriod: time.Minute,
		StartInterval: 2 * time.Second, Retries: 3}
	j.Services[0].Entrypoint = &[]string{"docker-entrypoint.sh"}
	j.Services[0].Command = &[]string{}
	j.Services[0].WorkingDir = "/srv"
	j.Services[0].Aliases = []string{"postgres", "db.internal"}
	j.Services[1].DependsOn = []Dependency{{"a", ServiceHealthy}}
	if err := j.Validate(); err != nil {
		t.Fatalf("job rejected: %v", err)
	}
	wire := mustMarshal(t, j)
	for _, want := range []string{`"interval":"30s"`, `"timeout":"5s"`, `"start_period":"1m0s"`,
		`"start_interval":"2s"`, `"retries":3`, `"entrypoint":[]`, `"command":[]`,
		`"depends_on":[{"service":"a","condition":"service_healthy"}`, `"aliases":["app"]`,
		`"working_dir":"/srv"`, `"healthcheck":{"test":["CMD-SHELL","pg_isready"]`} {
		if !strings.Contains(wire, want) {
			t.Errorf("wire form lacks %s: %s", want, wire)
		}
	}
	var back Job
	if err := json.Unmarshal([]byte(wire), &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(j, back) {
		t.Errorf("round trip changed job:\n%+v\n%+v", j, back)
	}
	if back.Entrypoint == nil || back.Services[0].Command == nil || back.Services[1].Entrypoint != nil || back.Services[1].Command != nil {
		t.Error("nil and empty entrypoints or commands were not kept distinct")
	}
	// A job without the new fields keeps today's wire form.
	plain := mustMarshal(t, padJob())
	for _, absent := range []string{"entrypoint", "depends_on", "aliases", "healthcheck"} {
		if strings.Contains(plain, absent) {
			t.Errorf("a plain job mentions %s on the wire: %s", absent, plain)
		}
	}
	if err := json.Unmarshal([]byte(`{"services":[{"name":"a","healthcheck":{"interval":"often"}}]}`), &back); err == nil {
		t.Error("bad healthcheck duration accepted")
	}
}

func TestJSONRoundTripNilSlicePointer(t *testing.T) {
	nilSlice := func() *[]string { var s []string; return &s }
	j := composeJob()
	j.Entrypoint = nilSlice()
	j.Services[1].Entrypoint = nilSlice()
	j.Services[1].Command = &[]string{"redis-server"}
	j.Services[0].Entrypoint = &[]string{"docker-entrypoint.sh"}
	j.Services[0].Command = nilSlice()
	if err := j.Validate(); err != nil {
		t.Fatalf("job rejected: %v", err)
	}
	wire := mustMarshal(t, j)
	if strings.Contains(wire, "null") {
		t.Errorf("an explicitly empty argv was written as null: %s", wire)
	}
	var back Job
	if err := json.Unmarshal([]byte(wire), &back); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]*[]string{
		"job entrypoint":     back.Entrypoint,
		"service entrypoint": back.Services[1].Entrypoint,
		"service command":    back.Services[0].Command,
	} {
		if p == nil || len(*p) != 0 {
			t.Errorf("%s: explicitly empty became %v", name, p)
		}
	}
	if back.Services[0].Entrypoint == nil || back.Services[1].Command == nil {
		t.Error("unset or set argvs changed")
	}
	if err := back.Validate(); err != nil {
		t.Errorf("round-tripped job rejected: %v", err)
	}
}

func TestMacOSTarget(t *testing.T) {
	native := Job{Target: TargetMacOS, Command: []string{"xcodebuild", "test", "", "-quiet"}, TimeLimit: time.Hour}
	if err := native.Validate(); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(native)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Job
	if err := json.Unmarshal(data, &decoded); err != nil || !reflect.DeepEqual(native, decoded) {
		t.Fatalf("round trip %s: %#v, %v", data, decoded, err)
	}
	legacy := decoded
	legacy.Target = ""
	if err := legacy.Validate(); err == nil || !strings.Contains(err.Error(), "image is empty") {
		t.Fatalf("runner ignoring target should refuse missing image: %v", err)
	}
	if legacy.ContentHash("snapshot") == decoded.ContentHash("snapshot") {
		t.Fatal("target missing from hash")
	}
	for name, change := range map[string]func(*Job){
		"target":     func(j *Job) { j.Target = "unknown" },
		"image":      func(j *Job) { j.Image = "alpine" },
		"entrypoint": func(j *Job) { j.Entrypoint = &[]string{} },
		"command":    func(j *Job) { j.Command = nil },
		"program":    func(j *Job) { j.Command = []string{""} },
		"NUL":        func(j *Job) { j.Command = []string{"echo", "x\x00y"} },
		"timeout":    func(j *Job) { j.TimeLimit = -1 },
		"env":        func(j *Job) { j.Env = map[string]string{"A": "x"} },
		"workdir":    func(j *Job) { j.WorkingDir = "dir" },
		"limits":     func(j *Job) { j.Limits.Pids = 50 },
		"services":   func(j *Job) { j.Services = []Service{{Name: "db"}} },
		"gpu":        func(j *Job) { j.GPU = true },
		"pads":       func(j *Job) { j.Pads = []Pad{{Name: "build"}} },
		"depends":    func(j *Job) { j.DependsOn = []Dependency{{}} },
		"aliases":    func(j *Job) { j.Aliases = []string{"app"} },
	} {
		j := native
		change(&j)
		if j.Validate() == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestContainerJobHashStaysCompatible(t *testing.T) {
	j := Job{Image: "alpine", Command: []string{"true"}, Limits: Limits{MemoryBytes: 4096, CPUMillis: 1000, Pids: 10}}
	if got := j.ContentHash("snapshot"); got != "7aa4e3ba690d3d6a255881eec57eaa634aeb8969adc0098069531fb304d05782" {
		t.Fatalf("hash %s", got)
	}
	j.Target = "other"
	if j.Validate() == nil {
		t.Fatal("accepted unknown target as Linux")
	}
}

// The runner sets ALLMYRAM_ARTIFACTS in the job's container, so no job or
// service may set it, in any case.
func TestArtifactsEnvReserved(t *testing.T) {
	ok := Job{Image: "docker.io/library/alpine:3.20", Command: []string{"true"},
		Limits: Limits{MemoryBytes: 256 << 20, CPUMillis: 1000, Pids: 512}}
	for _, key := range []string{"ALLMYRAM_ARTIFACTS", "allmyram_artifacts", "Allmyram_Artifacts"} {
		j := ok
		j.Env = map[string]string{key: "/tmp"}
		err := j.Validate()
		if err == nil || !strings.Contains(err.Error(), `"`+key+`" is set by the runner and cannot be overridden`) {
			t.Errorf("job env %s: err = %v, want it refused by name", key, err)
		}
		s := ok
		s.Services = []Service{{Name: "db", Image: "x", Env: map[string]string{key: "/tmp"}}}
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("service env %s: err = %v, want it refused by name", key, err)
		}
	}
}

// No pad can be mounted at or under the artifacts directory's mount.
func TestPadPathArtifactsReserved(t *testing.T) {
	for _, p := range []string{"/.allmyram-artifacts", "/.allmyram-artifacts/x"} {
		if err := CheckPadPath(p); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("CheckPadPath(%q) = %v, want it reserved", p, err)
		}
	}
}
