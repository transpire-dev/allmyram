package runner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"allmyram/internal/warden"
	"allmyram/job"
)

// awaitServices is the waiter for a run recorded WaitingForServices: the
// warden's Create started only the containers that wait on no healthcheck.
// It runs, through the warden, the healthchecks of the services a container
// still waits on, on Docker's timing rules, and starts each container
// through the warden as its dependencies are met: services first, the job's
// own container last. It returns nil once the job's container has started,
// or else how the run ended.
//
// Every backend call is made under a context that ends on Cancel, on the
// runner shutting down or when deadline fires, so none of them can hold the
// run past its time limit.
func (r *Runner) awaitServices(ctl *runCtl, rec Record, deadline <-chan time.Time) *outcome {
	// ctl.createCtx ends on Cancel and on shutdown.
	ctx, cancel := context.WithCancel(ctl.createCtx)
	defer cancel()
	// The deadline is watched beside the waiting, so that a call blocked in
	// the backend ends when it fires. Once it has fired the run has timed
	// out, even if the job's container started meanwhile: watch, which
	// would otherwise see the deadline, never will.
	timedOut := false
	stopWatching, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-deadline:
			timedOut = true
			cancel()
		case <-stopWatching:
		}
	}()
	o := r.startWhenReady(ctx, ctl, rec)
	close(stopWatching)
	<-watched
	if timedOut {
		return &outcomeTimedOut
	}
	return o
}

// serviceHealth is where one service's healthchecks stand.
type serviceHealth struct {
	check     job.Healthcheck
	startedAt time.Time
	// next is when the next check is due.
	next time.Time
	// failures counts the failed checks in a row since the start period.
	failures int
}

func newServiceHealth(check job.Healthcheck, startedAt time.Time) *serviceHealth {
	h := &serviceHealth{check: check, startedAt: startedAt}
	h.next = startedAt.Add(h.interval(startedAt))
	return h
}

// interval is how long to wait, at now, before the next check: as Docker
// does, StartInterval during the start period and Interval after it. Docker
// waits one interval before the first check too.
func (h *serviceHealth) interval(now time.Time) time.Duration {
	if now.Sub(h.startedAt) < h.check.StartPeriod {
		return h.check.StartInterval
	}
	return h.check.Interval
}

// counts reports whether a failed check begun at began counts towards
// Retries: as in Docker, failures begun in the start period don't.
func (h *serviceHealth) counts(began time.Time) bool {
	return began.Sub(h.startedAt) >= h.check.StartPeriod
}

// startWhenReady does awaitServices' work under ctx.
func (r *Runner) startWhenReady(ctx context.Context, ctl *runCtl, rec Record) *outcome {
	id, j := rec.RunID, rec.Job
	interrupted := func() *outcome {
		switch {
		case ctl.cancelRequested():
			return &outcomeCancelled
		case r.ctx.Err() != nil:
			return &outcomeRunnerRestarted
		default: // the deadline; awaitServices says so
			return &outcomeTimedOut
		}
	}
	// sandboxGone ends the run as watch does when Status finds no sandbox.
	sandboxGone := func(err error) *outcome {
		r.log.Error("run's sandbox is gone", "run_id", id, "err", err)
		return &outcome{state: Stopped, reason: "Error", exitCode: -1}
	}
	failed := func(detail string) *outcome {
		r.log.Info("run's services did not become ready", "run_id", id, "detail", detail)
		o := outcomeStartFailed
		o.detail = detail
		return &o
	}

	waitedOn := map[string]bool{}
	for _, name := range healthWaitedOn(j, nil) {
		waitedOn[name] = true
	}
	checks := map[string]*job.Healthcheck{}
	for _, s := range j.Services {
		checks[s.Name] = s.Healthcheck
	}
	started, healthy := map[string]bool{}, map[string]bool{}
	health := map[string]*serviceHealth{} // the started services whose health is waited on
	markStarted := func(name string, at time.Time) {
		started[name] = true
		if waitedOn[name] {
			health[name] = newServiceHealth(*checks[name], at)
		}
	}
	// Create returned just before this began, with these started.
	now := time.Now()
	for _, name := range j.InitialStarts() {
		markStarted(name, now)
	}
	// The run's services use memory and CPU before its job starts, and a
	// check may be a long interval away: the run's usage is sampled from
	// the start and every poll, as watch does once the job has started.
	// Each Status call gets at most a poll, so a slow warden holds up the
	// checks and starts by no more than that. A sandbox Status finds gone
	// ends the wait, as watch ends a run, before its zeros are counted.
	errStatusGone := errors.New("the warden's status of the run is unknown")
	sampleUsage := func() (gone bool) {
		sctx, cancel := context.WithTimeout(ctx, r.poll)
		defer cancel()
		st, err := r.backend.Status(sctx, id)
		switch {
		case err != nil:
			return false
		case st.State == warden.StateUnknown:
			return true
		}
		r.usage.polled(id, st.Usage, time.Now())
		return false
	}
	if sampleUsage() {
		return sandboxGone(errStatusGone)
	}
	sampling := time.NewTicker(r.poll)
	defer sampling.Stop()
	callFailing := false
	for {
		for next := j.Startable(started, healthy); len(next) > 0; next = j.Startable(started, healthy) {
			for _, name := range next {
				if name == job.MainContainer {
					if err := r.recordJobStarted(id, true); err != nil {
						return failed("could not record the run (details in the runner's log)")
					}
				}
				err := r.backend.Start(ctx, warden.StartRequest{RunID: id, Job: j, Container: name})
				if err != nil && ctx.Err() != nil {
					return interrupted()
				}
				var refused *warden.Error
				if name == job.MainContainer && errors.As(err, &refused) {
					// The warden answered, and didn't start it.
					r.recordJobStarted(id, false) // a failure is logged; the job is then taken to have started
				}
				if isSandboxGone(err) {
					return sandboxGone(err)
				}
				if err != nil {
					r.log.Error("start container", "run_id", id, "container", name, "err", err)
					return failed(startRefusedDetail(name, err))
				}
				if name == job.MainContainer {
					r.recordRunning(id)
					return nil
				}
				markStarted(name, time.Now())
			}
		}

		svc := nextCheck(health, healthy)
		if svc == "" {
			// job.Validate refuses dependency graphs where this could happen.
			r.log.Error("run waits on no service that can become healthy", "run_id", id, "started", slices.Sorted(maps.Keys(started)))
			return failed("the runner could not work out what the job waits for (details in the runner's log)")
		}
		h := health[svc]
		wait := time.NewTimer(time.Until(h.next))
	waiting:
		for {
			select {
			case <-ctx.Done():
				wait.Stop()
				return interrupted()
			case <-sampling.C:
				if sampleUsage() {
					wait.Stop()
					return sandboxGone(errStatusGone)
				}
			case <-wait.C:
				break waiting
			}
		}

		began := time.Now()
		resp, err := r.backend.Healthcheck(ctx, warden.HealthcheckRequest{RunID: id, Job: j, Service: svc})
		if err == nil {
			r.usage.polled(id, resp.Usage, time.Now())
		}
		var refused *warden.Error
		switch {
		case err != nil && ctx.Err() != nil:
			return interrupted()
		case isSandboxGone(err):
			return sandboxGone(err)
		case errors.As(err, &refused):
			r.log.Error("run a service's healthcheck", "run_id", id, "service", svc, "err", err)
			detail := refused.Detail
			if detail == "" {
				detail = fmt.Sprintf("could not run service %q's healthcheck (details in the runner's log)", svc)
			}
			return failed(detail + logTailSuffix(resp.LogTail))
		case err != nil:
			// The call never got an answer, which says nothing about the
			// service; try again at the next interval, as with Status.
			if !callFailing {
				r.log.Warn("could not reach the warden to check a service's health; retrying", "run_id", id, "service", svc, "err", err)
			}
			callFailing = true
		case resp.Exited:
			return failed(fmt.Sprintf("service %q exited before it was healthy", svc) + logTailSuffix(resp.LogTail))
		case resp.Healthy:
			callFailing = false
			healthy[svc] = true
			r.recordWaitingFor(id, healthWaitedOn(j, healthy))
			continue
		default:
			callFailing = false
			if h.counts(began) {
				h.failures++
			}
			if h.failures >= h.check.Retries {
				detail := fmt.Sprintf("service %q did not become healthy after %d checks", svc, h.failures)
				if out := strings.TrimRight(capHead(resp.Output, warden.MaxReportBytes), "\n"); out != "" {
					detail += ": " + out
				}
				return failed(detail + logTailSuffix(resp.LogTail))
			}
		}
		now := time.Now()
		h.next = now.Add(h.interval(now))
	}
}

// nextCheck names the started service, not yet healthy, whose check is due
// first, or "" if there is none.
func nextCheck(health map[string]*serviceHealth, healthy map[string]bool) string {
	best := ""
	for name, h := range health {
		if healthy[name] {
			continue
		}
		if best == "" || h.next.Before(health[best].next) || h.next.Equal(health[best].next) && name < best {
			best = name
		}
	}
	return best
}

// healthWaitedOn lists, in the job's order, the services not yet healthy
// whose health some container waits on. A container that waits on a
// service's health starts only once it passes, so it has not started yet.
func healthWaitedOn(j job.Job, healthy map[string]bool) []string {
	needed := map[string]bool{}
	note := func(deps []job.Dependency) {
		for _, d := range deps {
			if d.Condition == job.ServiceHealthy {
				needed[d.Service] = true
			}
		}
	}
	note(j.DependsOn)
	for _, s := range j.Services {
		note(s.DependsOn)
	}
	var out []string
	for _, s := range j.Services {
		if needed[s.Name] && !healthy[s.Name] {
			out = append(out, s.Name)
		}
	}
	return out
}

// recordRunning records that the job's container of a waiting run has
// started. A run that has ended meanwhile keeps its outcome; watch sees it.
func (r *Runner) recordRunning(runID string) {
	_, err := r.update(runID, func(cur *Record) bool {
		if cur.State != WaitingForServices {
			return false
		}
		cur.State, cur.WaitingFor = Running, nil
		return true
	})
	if err != nil {
		r.log.Error("record running run", "run_id", runID, "err", err)
	}
}

// recordJobStarted records whether the run's job may have started: true
// before the runner asks the warden to start the job's container, false
// once the warden has refused. The record stores it whatever the run's
// state, so an ending recorded meanwhile can't lose it.
func (r *Runner) recordJobStarted(runID string, started bool) error {
	_, err := r.update(runID, func(cur *Record) bool {
		if cur.JobStarted == started {
			return false
		}
		cur.JobStarted = started
		return true
	})
	if err != nil {
		r.log.Error("record whether the run's job started", "run_id", runID, "started", started, "err", err)
	}
	return err
}

// recordWaitingFor records the services a waiting run still waits on.
func (r *Runner) recordWaitingFor(runID string, waitingFor []string) {
	_, err := r.update(runID, func(cur *Record) bool {
		if cur.State != WaitingForServices || slices.Equal(cur.WaitingFor, waitingFor) {
			return false
		}
		cur.WaitingFor = waitingFor
		return true
	})
	if err != nil {
		r.log.Error("record the services a run waits for", "run_id", runID, "err", err)
	}
}

// isSandboxGone reports whether err is the warden's refusal of a run whose
// sandbox is not there, as when a Mac runner's VM has gone down.
func isSandboxGone(err error) bool {
	var refused *warden.Error
	return errors.As(err, &refused) && refused.Detail == warden.SandboxGoneDetail
}

// startRefusedDetail says, in words fit for the client, why the warden did
// not start a container: the warden's Detail, never its error text, which
// can hold runsc's.
func startRefusedDetail(container string, err error) string {
	var refused *warden.Error
	if errors.As(err, &refused) && refused.Detail != "" {
		return refused.Detail
	}
	what := fmt.Sprintf("service %q", container)
	if container == job.MainContainer {
		what = "the job's container"
	}
	return fmt.Sprintf("the warden could not start %s (details in the runner's log)", what)
}

// logTailSuffix ends a start failure's detail with the end of the service's
// log, if it wrote any.
func logTailSuffix(tail string) string {
	if tail == "" {
		return ""
	}
	return "\n--- end of its log ---\n" + capTail(tail, warden.MaxReportBytes)
}

// capHead returns at most n bytes from the start of s, cut on a character
// boundary. The warden caps what it sends already; this keeps a detail's
// size bounded whatever a backend sends.
func capHead(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// capTail returns at most n bytes from the end of s, cut on a character
// boundary.
func capTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := len(s) - n
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	return s[cut:]
}
