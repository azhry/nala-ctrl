package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/shirou/gopsutil/v4/process"
)

const (
	jobStatusHealthy    = "healthy"
	jobStatusUnhealthy  = "unhealthy"
	jobStatusFailed     = "failed"
	jobStatusRunning    = "running"
	jobHistoryLimit     = 50
	jobRecentRunsLimit  = 15
	jobOutputLineLimit  = 200
	jobOutputByteLimit  = 24 * 1024
	jobNameLimit        = 80
	jobDescriptionLimit = 1000
	jobScriptByteLimit  = 64 * 1024
	jobRunTimeout       = 10 * time.Minute
)

type JobSchedule struct {
	IntervalMinutes int `json:"intervalMinutes"`
	OffsetMinutes   int `json:"offsetMinutes"`
}

type Job struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Script      string      `json:"script"`
	Enabled     bool        `json:"enabled"`
	Schedule    JobSchedule `json:"schedule"`
	NextRunAt   time.Time   `json:"nextRunAt"`
	LastRun     *JobRun     `json:"lastRun,omitempty"`
}

type JobDefinitionInput struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Script      string      `json:"script"`
	Enabled     bool        `json:"enabled"`
	Schedule    JobSchedule `json:"schedule"`
}

type JobRun struct {
	ID         string     `json:"id"`
	JobID      string     `json:"jobId"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Status     string     `json:"status"`
	Summary    string     `json:"summary"`
	ExitCode   *int       `json:"exitCode,omitempty"`
}

type starterJobDefinition struct {
	ID                   string      `json:"id"`
	Name                 string      `json:"name"`
	Description          string      `json:"description"`
	ScriptName           string      `json:"scriptName"`
	PreviousScriptSHA256 []string    `json:"previousScriptSHA256,omitempty"`
	Schedule             JobSchedule `json:"schedule"`
}

type jobScriptReplacement struct {
	Token     string `json:"token"`
	Field     string `json:"field"`
	MinLength int    `json:"minLength,omitempty"`
	MaxLength int    `json:"maxLength,omitempty"`
}

type legacyJobScriptDefinition struct {
	ScriptName   string                 `json:"scriptName"`
	Replacements []jobScriptReplacement `json:"replacements,omitempty"`
}

type jobScriptManifest struct {
	Starters        []starterJobDefinition               `json:"starters"`
	LegacyKindField string                               `json:"legacyKindField"`
	LegacyKinds     map[string]legacyJobScriptDefinition `json:"legacyKinds"`
}

type manualJobRequest struct {
	jobID  string
	result chan manualJobResult
}

type manualJobResult struct {
	run JobRun
	err error
}

type JobScheduler struct {
	mu               sync.RWMutex
	runMu            sync.Mutex
	manager          *Manager
	path             string
	state            jobsFile
	loadErr          error
	errorHandler     func(string)
	ctx              context.Context
	cancel           context.CancelFunc
	done             chan struct{}
	manualRequests   chan manualJobRequest
	manualRunPending map[string]bool
	childrenMu       sync.Mutex
	managedChildren  map[int32]int64
}

func newJobScheduler(manager *Manager, path string, pathErr error) *JobScheduler {
	return &JobScheduler{
		manager: manager, path: path, loadErr: pathErr, managedChildren: make(map[int32]int64),
		manualRequests: make(chan manualJobRequest), manualRunPending: make(map[string]bool),
	}
}

func (s *JobScheduler) SetErrorHandler(handler func(string)) {
	s.mu.Lock()
	s.errorHandler = handler
	s.mu.Unlock()
}

func (s *JobScheduler) reportError(message string) {
	s.mu.RLock()
	handler := s.errorHandler
	s.mu.RUnlock()
	if handler != nil {
		handler(message)
	}
}

func (s *JobScheduler) Start(parent context.Context) error {
	s.mu.Lock()
	if s.loadErr != nil {
		err := s.loadErr
		s.mu.Unlock()
		return err
	}
	if s.cancel != nil {
		s.mu.Unlock()
		return errors.New("job scheduler is already started")
	}
	if err := s.loadOrSeedLocked(time.Now()); err != nil {
		s.loadErr = err
		s.mu.Unlock()
		return err
	}
	s.ctx, s.cancel = context.WithCancel(parent)
	s.done = make(chan struct{})
	ctx := s.ctx
	done := s.done
	s.mu.Unlock()
	go s.loop(ctx, done)
	return nil
}

func (s *JobScheduler) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	done := s.done
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		if done != nil {
			<-done
		}
	}
	s.stopManagedScriptChildren()
}

func (s *JobScheduler) GetJobs() ([]Job, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.loadErr != nil {
		return nil, errors.New("saved jobs could not be loaded")
	}
	jobs := make([]Job, 0, len(s.state.Jobs))
	for _, saved := range s.state.Jobs {
		jobs = append(jobs, jobFromStored(saved))
	}
	return jobs, nil
}

func jobFromStored(saved storedJob) Job {
	job := Job{
		ID: saved.ID, Name: saved.Name, Description: saved.Description,
		Script: saved.Script, Enabled: saved.Enabled,
		Schedule: saved.Schedule, NextRunAt: saved.NextRunAt,
	}
	if len(saved.Runs) > 0 {
		last := saved.Runs[len(saved.Runs)-1].JobRun
		job.LastRun = &last
	}
	return job
}

func (s *JobScheduler) RunJobNow(jobID string) (JobRun, error) {
	s.mu.Lock()
	if s.loadErr != nil {
		s.mu.Unlock()
		return JobRun{}, errors.New("saved jobs could not be run")
	}
	if s.findJobLocked(jobID) == nil {
		s.mu.Unlock()
		return JobRun{}, errors.New("job was not found")
	}
	if s.cancel == nil || s.ctx == nil || s.ctx.Err() != nil {
		s.mu.Unlock()
		return JobRun{}, errors.New("job scheduler is not running")
	}
	if s.manualRunPending[jobID] {
		s.mu.Unlock()
		return JobRun{}, errors.New("this job already has a manual run pending or running")
	}
	s.manualRunPending[jobID] = true
	ctx := s.ctx
	s.mu.Unlock()

	request := manualJobRequest{jobID: jobID, result: make(chan manualJobResult, 1)}
	select {
	case s.manualRequests <- request:
	case <-ctx.Done():
		s.clearManualRunPending(jobID)
		return JobRun{}, errors.New("job scheduler stopped before the manual run could start")
	}

	result := <-request.result
	return result.run, result.err
}

func (s *JobScheduler) clearManualRunPending(jobID string) {
	s.mu.Lock()
	delete(s.manualRunPending, jobID)
	s.mu.Unlock()
}

func (s *JobScheduler) GetJobRuns(jobID string) ([]JobRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.loadErr != nil {
		return nil, errors.New("saved job runs could not be loaded")
	}
	saved := s.findJobLocked(jobID)
	if saved == nil {
		return nil, errors.New("job was not found")
	}
	start := len(saved.Runs) - jobRecentRunsLimit
	if start < 0 {
		start = 0
	}
	runs := make([]JobRun, 0, len(saved.Runs)-start)
	for i := len(saved.Runs) - 1; i >= start; i-- {
		runs = append(runs, saved.Runs[i].JobRun)
	}
	return runs, nil
}

func (s *JobScheduler) GetJobRunLog(jobID, runID string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.loadErr != nil {
		return nil, errors.New("saved job output could not be loaded")
	}
	saved := s.findJobLocked(jobID)
	if saved == nil {
		return nil, errors.New("job was not found")
	}
	for _, run := range saved.Runs {
		if run.ID == runID {
			return append([]string{}, run.Output...), nil
		}
	}
	return nil, errors.New("job run was not found")
}

func (s *JobScheduler) CreateJob(input JobDefinitionInput) (Job, error) {
	normalized, err := normalizeJobDefinition(input)
	if err != nil {
		return Job{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return Job{}, errors.New("saved jobs could not be updated")
	}
	if err := jobDefinitionConflict(s.state.Jobs, normalized.Name, ""); err != nil {
		return Job{}, err
	}
	jobID := newJobID()
	for s.findJobLocked(jobID) != nil {
		jobID = newJobID()
	}
	saved := storedJob{
		ID: jobID, Name: normalized.Name, Description: normalized.Description, Script: normalized.Script,
		Enabled: normalized.Enabled, Schedule: normalized.Schedule,
		NextRunAt: nextJobRunAt(normalized.Schedule, time.Now()), Runs: []storedJobRun{},
	}
	previous := s.state.Jobs
	s.state.Jobs = append(append([]storedJob{}, previous...), saved)
	if err := writeJobsFile(s.path, s.state); err != nil {
		s.state.Jobs = previous
		return Job{}, errors.New("the job could not be saved")
	}
	return jobFromStored(saved), nil
}

func (s *JobScheduler) UpdateJob(jobID string, input JobDefinitionInput) (Job, error) {
	normalized, err := normalizeJobDefinition(input)
	if err != nil {
		return Job{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return Job{}, errors.New("saved jobs could not be updated")
	}
	saved := s.findJobLocked(jobID)
	if saved == nil {
		return Job{}, errors.New("job was not found")
	}
	if err := jobDefinitionConflict(s.state.Jobs, normalized.Name, jobID); err != nil {
		return Job{}, err
	}
	previous := *saved
	saved.Name = normalized.Name
	saved.Description = normalized.Description
	saved.Script = normalized.Script
	saved.Enabled = normalized.Enabled
	if previous.Schedule != normalized.Schedule || (!previous.Enabled && normalized.Enabled) || saved.NextRunAt.IsZero() {
		saved.NextRunAt = nextJobRunAt(normalized.Schedule, time.Now())
	}
	saved.Schedule = normalized.Schedule
	if err := writeJobsFile(s.path, s.state); err != nil {
		*saved = previous
		return Job{}, errors.New("the job could not be saved")
	}
	return jobFromStored(*saved), nil
}

func (s *JobScheduler) DeleteJob(jobID string) error {
	if !s.runMu.TryLock() {
		return errors.New("a job is running; wait for the current run to finish before deleting it")
	}
	defer s.runMu.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return errors.New("saved jobs could not be updated")
	}
	index := -1
	for i := range s.state.Jobs {
		if s.state.Jobs[i].ID == jobID {
			index = i
			break
		}
	}
	if index < 0 {
		return errors.New("job was not found")
	}
	if s.manualRunPending[jobID] {
		return errors.New("this job has a manual run pending; wait for it to finish before deleting it")
	}
	for _, run := range s.state.Jobs[index].Runs {
		if run.Status == jobStatusRunning {
			return errors.New("this job is running; wait for the run to finish before deleting it")
		}
	}
	previous := s.state.Jobs
	s.state.Jobs = append(append([]storedJob{}, previous[:index]...), previous[index+1:]...)
	if err := writeJobsFile(s.path, s.state); err != nil {
		s.state.Jobs = previous
		return errors.New("the job could not be deleted")
	}
	return nil
}

func normalizeJobDefinition(input JobDefinitionInput) (JobDefinitionInput, error) {
	normalized := JobDefinitionInput{Enabled: input.Enabled, Schedule: input.Schedule, Script: input.Script}
	normalized.Name = strings.TrimSpace(input.Name)
	if normalized.Name == "" {
		return JobDefinitionInput{}, errors.New("a job name is required")
	}
	if utf8.RuneCountInString(normalized.Name) > jobNameLimit {
		return JobDefinitionInput{}, fmt.Errorf("keep the job name to %d characters or fewer", jobNameLimit)
	}
	normalized.Description = strings.TrimSpace(input.Description)
	if utf8.RuneCountInString(normalized.Description) > jobDescriptionLimit {
		return JobDefinitionInput{}, fmt.Errorf("keep the job description to %d characters or fewer", jobDescriptionLimit)
	}
	if strings.TrimSpace(normalized.Script) == "" {
		return JobDefinitionInput{}, errors.New("a Bash script is required")
	}
	if len(normalized.Script) > jobScriptByteLimit {
		return JobDefinitionInput{}, fmt.Errorf("keep the Bash script to %d bytes or fewer", jobScriptByteLimit)
	}
	if strings.IndexByte(normalized.Script, 0) >= 0 {
		return JobDefinitionInput{}, errors.New("the Bash script contains a null byte")
	}
	if err := validateJobSchedule(normalized.Schedule); err != nil {
		return JobDefinitionInput{}, err
	}
	return normalized, nil
}

func jobDefinitionConflict(jobs []storedJob, name, excludeID string) error {
	for _, job := range jobs {
		if job.ID == excludeID {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(job.Name), strings.TrimSpace(name)) {
			return fmt.Errorf("a job named %q already exists", name)
		}
	}
	return nil
}

func newJobID() string {
	var value [8]byte
	if _, err := rand.Read(value[:]); err == nil {
		return "job-" + hex.EncodeToString(value[:])
	}
	return fmt.Sprintf("job-%d", time.Now().UnixNano())
}

func validateJobSchedule(schedule JobSchedule) error {
	if schedule.IntervalMinutes < 1 || schedule.IntervalMinutes > 1440 {
		return errors.New("interval must be between 1 and 1440 whole minutes")
	}
	if schedule.OffsetMinutes < 0 || schedule.OffsetMinutes >= schedule.IntervalMinutes {
		return errors.New("offset must be within the selected interval")
	}
	return nil
}

func nextJobRunAt(schedule JobSchedule, after time.Time) time.Time {
	if validateJobSchedule(schedule) != nil {
		return time.Time{}
	}
	location := after.Location()
	anchor := time.Date(after.Year(), after.Month(), after.Day(), 0, schedule.OffsetMinutes, 0, 0, location)
	if anchor.After(after) {
		return anchor
	}
	interval := time.Duration(schedule.IntervalMinutes) * time.Minute
	steps := after.Sub(anchor)/interval + 1
	return anchor.Add(steps * interval)
}

func advanceJobRunAt(schedule JobSchedule, previous, after time.Time) time.Time {
	if previous.IsZero() || validateJobSchedule(schedule) != nil {
		return nextJobRunAt(schedule, after)
	}
	if previous.After(after) {
		return previous
	}
	interval := time.Duration(schedule.IntervalMinutes) * time.Minute
	steps := after.Sub(previous)/interval + 1
	return previous.Add(steps * interval)
}

func (s *JobScheduler) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.runDue(ctx, now)
		case request := <-s.manualRequests:
			if ctx.Err() != nil {
				s.clearManualRunPending(request.jobID)
				request.result <- manualJobResult{err: errors.New("job scheduler stopped before the manual run could start")}
				return
			}
			s.runMu.Lock()
			run, err := s.executeJob(ctx, request.jobID)
			s.runMu.Unlock()
			s.clearManualRunPending(request.jobID)
			request.result <- manualJobResult{run: run, err: err}
		}
	}
}

func (s *JobScheduler) runDue(ctx context.Context, now time.Time) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	var due []string
	s.mu.Lock()
	if s.loadErr != nil {
		s.mu.Unlock()
		return
	}
	changed := false
	previousNextRuns := make(map[string]time.Time)
	for i := range s.state.Jobs {
		job := &s.state.Jobs[i]
		if job.NextRunAt.IsZero() || job.NextRunAt.After(now) {
			continue
		}
		previousNextRuns[job.ID] = job.NextRunAt
		job.NextRunAt = advanceJobRunAt(job.Schedule, job.NextRunAt, now)
		changed = true
		if job.Enabled {
			due = append(due, job.ID)
		}
	}
	if changed {
		if err := writeJobsFile(s.path, s.state); err != nil {
			for i := range s.state.Jobs {
				if previous, exists := previousNextRuns[s.state.Jobs[i].ID]; exists {
					s.state.Jobs[i].NextRunAt = previous
				}
			}
			s.mu.Unlock()
			s.reportError("Nala Ctrl could not save the next scheduled job times.")
			return
		}
	}
	s.mu.Unlock()
	for _, jobID := range due {
		if ctx.Err() != nil {
			return
		}
		_, _ = s.executeJob(ctx, jobID)
	}
}

func (s *JobScheduler) executeJob(ctx context.Context, jobID string) (JobRun, error) {
	started := time.Now()
	run := storedJobRun{JobRun: JobRun{ID: newJobRunID(), JobID: jobID, StartedAt: started, Status: jobStatusRunning, Summary: "The check is running."}}
	s.mu.Lock()
	saved := s.findJobLocked(jobID)
	if saved == nil {
		s.mu.Unlock()
		return JobRun{}, errors.New("job was not found")
	}
	script := saved.Script
	jobName := saved.Name
	previousRuns := saved.Runs
	saved.Runs = append(saved.Runs, run)
	if len(saved.Runs) > jobHistoryLimit {
		saved.Runs = append([]storedJobRun(nil), saved.Runs[len(saved.Runs)-jobHistoryLimit:]...)
	}
	if err := writeJobsFile(s.path, s.state); err != nil {
		saved.Runs = previousRuns
		s.mu.Unlock()
		s.reportError("Nala Ctrl could not save a job run, so that run was skipped.")
		return JobRun{}, errors.New("the manual job run could not be saved")
	}
	s.mu.Unlock()
	scriptResult := runJobScript(ctx, script, s.jobScriptEnvironment(jobID, jobName), s.registerManagedScriptChild)
	if output, markerErr := stripManagedScriptChildMarkers(scriptResult.output); markerErr != nil {
		scriptResult.status = jobStatusFailed
		exitCode := 2
		scriptResult.exitCode = &exitCode
		scriptResult.output = append(output, markerErr.Error())
		scriptResult.summary = markerErr.Error()
	} else {
		scriptResult.output = output
		scriptResult.summary = firstJobSummary(output, valueOrZero(scriptResult.exitCode))
	}
	run.Status = scriptResult.status
	run.Summary = scriptResult.summary
	run.ExitCode = scriptResult.exitCode
	run.Output = scriptResult.output
	finished := time.Now()
	run.FinishedAt = &finished
	run.Output = boundJobOutput(run.Output)
	s.mu.Lock()
	var saveErr error
	if saved := s.findJobLocked(jobID); saved != nil {
		for i := range saved.Runs {
			if saved.Runs[i].ID == run.ID {
				saved.Runs[i] = run
				break
			}
		}
		saveErr = writeJobsFile(s.path, s.state)
	}
	s.mu.Unlock()
	if saveErr != nil {
		s.reportError("Nala Ctrl could not save the completed job run.")
		return run.JobRun, errors.New("the completed manual job run could not be saved")
	}
	return run.JobRun, nil
}

func (s *JobScheduler) registerManagedScriptChild(parentPID, childPID int32, parentCreateTime int64) bool {
	if parentPID <= 4 || childPID <= 4 || parentPID == childPID || parentCreateTime <= 0 || !processIdentityMatches(parentPID, parentCreateTime) {
		return false
	}
	child, err := process.NewProcess(childPID)
	if err != nil {
		return false
	}
	childCreateTime, err := child.CreateTime()
	if err != nil || childCreateTime <= 0 || !processTreeContains(parentPID, parentCreateTime, childPID) || !processIdentityMatches(childPID, childCreateTime) {
		return false
	}
	s.childrenMu.Lock()
	defer s.childrenMu.Unlock()
	for pid, created := range s.managedChildren {
		if !processIdentityMatches(pid, created) {
			delete(s.managedChildren, pid)
		}
	}
	if existing, exists := s.managedChildren[childPID]; exists && existing != childCreateTime && processIdentityMatches(childPID, existing) {
		return false
	}
	s.managedChildren[childPID] = childCreateTime
	return true
}

func (s *JobScheduler) stopManagedScriptChildren() {
	s.childrenMu.Lock()
	children := make(map[int32]int64, len(s.managedChildren))
	for pid, created := range s.managedChildren {
		children[pid] = created
	}
	s.childrenMu.Unlock()
	for pid, created := range children {
		if !processIdentityMatches(pid, created) {
			continue
		}
		if runtime.GOOS == "windows" {
			_ = terminateProcessTree(pid, created)
			continue
		}
		if child, err := process.NewProcess(pid); err == nil && processIdentityMatches(pid, created) {
			_ = child.Kill()
		}
	}
	s.childrenMu.Lock()
	for pid, created := range children {
		if s.managedChildren[pid] == created {
			delete(s.managedChildren, pid)
		}
	}
	s.childrenMu.Unlock()
}

func valueOrZero(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

func (s *JobScheduler) findJobLocked(id string) *storedJob {
	for i := range s.state.Jobs {
		if s.state.Jobs[i].ID == id {
			return &s.state.Jobs[i]
		}
	}
	return nil
}

func newJobRunID() string {
	var value [12]byte
	if _, err := rand.Read(value[:]); err == nil {
		return "job-run-" + hex.EncodeToString(value[:])
	}
	return fmt.Sprintf("job-run-%d", time.Now().UnixNano())
}

func boundJobOutput(lines []string) []string {
	if len(lines) > jobOutputLineLimit {
		lines = lines[len(lines)-jobOutputLineLimit:]
	}
	bounded := make([]string, 0, len(lines))
	used := 0
	for _, line := range lines {
		line = strings.ToValidUTF8(strings.TrimSpace(line), "�")
		line = strings.ReplaceAll(line, "\x00", "")
		if line == "" {
			continue
		}
		remaining := jobOutputByteLimit - used
		if remaining <= 0 {
			break
		}
		if len(line) > remaining {
			line = line[:remaining]
			for len(line) > 0 && !utf8.ValidString(line) {
				line = line[:len(line)-1]
			}
		}
		bounded = append(bounded, line)
		used += len(line)
	}
	return bounded
}
