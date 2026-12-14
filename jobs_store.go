package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	jobsFileVersion              = 4
	legacyJobsFileVersion        = 1
	parameterizedJobsFileVersion = 2
	scriptJobsFileVersion        = 3
)

type jobsFile struct {
	Version int         `json:"version"`
	Jobs    []storedJob `json:"jobs"`
}

type storedJob struct {
	ID          string                     `json:"id"`
	Name        string                     `json:"name"`
	Description string                     `json:"description"`
	Script      string                     `json:"script,omitempty"`
	Enabled     bool                       `json:"enabled"`
	Schedule    JobSchedule                `json:"schedule"`
	NextRunAt   time.Time                  `json:"nextRunAt"`
	Runs        []storedJobRun             `json:"runs"`
	Extra       map[string]json.RawMessage `json:"-"`
}

func (job *storedJob) UnmarshalJSON(data []byte) error {
	type storedJobFields storedJob
	var fields storedJobFields
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*job = storedJob(fields)
	var extra map[string]json.RawMessage
	if err := json.Unmarshal(data, &extra); err != nil {
		return err
	}
	known := []string{"id", "name", "description", "script", "enabled", "schedule", "nextRunAt", "runs"}
	for key := range extra {
		for _, field := range known {
			if strings.EqualFold(key, field) {
				delete(extra, key)
				break
			}
		}
	}
	job.Extra = extra
	return nil
}

func (job storedJob) MarshalJSON() ([]byte, error) {
	type storedJobFields storedJob
	data, err := json.Marshal(storedJobFields(job))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	for key, value := range job.Extra {
		if _, exists := fields[key]; exists {
			continue
		}
		fields[key] = value
	}
	return json.Marshal(fields)
}

type storedJobRun struct {
	JobRun
	Output []string `json:"output"`
}

func defaultJobsStorePath() (string, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find user config folder: %w", err)
	}
	if strings.TrimSpace(configDir) == "" {
		return "", errors.New("user config folder is empty")
	}
	return filepath.Join(configDir, "Nala Ctrl", "jobs.json"), nil
}

func (s *JobScheduler) loadOrSeedLocked(now time.Time) error {
	data, err := os.ReadFile(s.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read saved jobs: %w", err)
	}
	if errors.Is(err, os.ErrNotExist) {
		s.state = seededJobsFile(now)
		return writeJobsFile(s.path, s.state)
	}
	var saved jobsFile
	if err := json.Unmarshal(data, &saved); err != nil {
		return fmt.Errorf("decode saved jobs: %w", err)
	}
	if saved.Version != legacyJobsFileVersion && saved.Version != parameterizedJobsFileVersion && saved.Version != scriptJobsFileVersion && saved.Version != jobsFileVersion {
		return fmt.Errorf("unsupported saved jobs version %d", saved.Version)
	}
	if saved.Version == legacyJobsFileVersion {
		if err := migrateLegacyJobs(&saved); err != nil {
			return err
		}
	} else if saved.Version == parameterizedJobsFileVersion {
		if err := migrateParameterizedJobs(&saved); err != nil {
			return err
		}
	}
	refreshOutdatedStarterScripts(&saved)
	jobsByID := make(map[string]storedJob, len(saved.Jobs))
	loaded := make([]storedJob, 0, len(saved.Jobs))
	for _, job := range saved.Jobs {
		if job.ID == "" {
			return errors.New("saved jobs contain a job without an identifier")
		}
		job.Name = strings.TrimSpace(job.Name)
		if job.Name == "" || utf8.RuneCountInString(job.Name) > jobNameLimit {
			return fmt.Errorf("saved job %q has an invalid name", job.ID)
		}
		job.Description = strings.TrimSpace(job.Description)
		if utf8.RuneCountInString(job.Description) > jobDescriptionLimit {
			return fmt.Errorf("saved job %q has an invalid description", job.ID)
		}
		if _, duplicate := jobsByID[job.ID]; duplicate {
			return fmt.Errorf("saved job %q is duplicated", job.ID)
		}
		if strings.TrimSpace(job.Script) == "" || len(job.Script) > jobScriptByteLimit || strings.IndexByte(job.Script, 0) >= 0 {
			return fmt.Errorf("saved job %q has invalid Bash source", job.ID)
		}
		if err := jobDefinitionConflict(loaded, job.Name, ""); err != nil {
			return fmt.Errorf("saved job %q conflicts with another job", job.ID)
		}
		if err := validateJobSchedule(job.Schedule); err != nil {
			return fmt.Errorf("saved job %q has an invalid schedule", job.ID)
		}
		if job.Runs == nil {
			job.Runs = []storedJobRun{}
		}
		runIDs := make(map[string]bool, len(job.Runs))
		for _, run := range job.Runs {
			if run.ID == "" || run.JobID != job.ID || runIDs[run.ID] || !validJobRunStatus(run.Status) {
				return fmt.Errorf("saved job %q contains an invalid run", job.ID)
			}
			runIDs[run.ID] = true
		}
		if len(job.Runs) > jobHistoryLimit {
			job.Runs = append([]storedJobRun(nil), job.Runs[len(job.Runs)-jobHistoryLimit:]...)
		}
		for i := range job.Runs {
			job.Runs[i].Output = boundJobOutput(job.Runs[i].Output)
			if job.Runs[i].Status == jobStatusRunning {
				job.Runs[i].Status = jobStatusFailed
				job.Runs[i].Summary = "The app closed before this job finished."
				finishedAt := now
				job.Runs[i].FinishedAt = &finishedAt
				job.Runs[i].Output = append(job.Runs[i].Output, "The app closed before the job finished.")
			}
		}
		if job.NextRunAt.IsZero() {
			job.NextRunAt = nextJobRunAt(job.Schedule, now)
		} else if !job.NextRunAt.After(now) {
			job.NextRunAt = advanceJobRunAt(job.Schedule, job.NextRunAt, now)
		}
		jobsByID[job.ID] = job
		loaded = append(loaded, job)
	}
	s.state = jobsFile{Version: jobsFileVersion, Jobs: loaded}
	return writeJobsFile(s.path, s.state)
}

// migrateLegacyJobs upgrades version 1 fixed definitions to editable scripts.
func migrateLegacyJobs(saved *jobsFile) error {
	starters := make(map[string]starterJobDefinition)
	for _, starter := range embeddedJobScriptManifest().Starters {
		starters[starter.ID] = starter
	}
	for i := range saved.Jobs {
		job := &saved.Jobs[i]
		starter, known := starters[job.ID]
		if !known {
			return fmt.Errorf("saved job %q is not supported", job.ID)
		}
		job.Script = embeddedStarterJobScript(starter.ScriptName)
		job.Enabled = true
		job.Name = starter.Name
		job.Description = starter.Description
	}
	saved.Version = jobsFileVersion
	return nil
}

// migrateParameterizedJobs replaces version 2 kind-based definitions with
// their corresponding editable starter source while preserving scheduling
// metadata, run history, and user labels.
func migrateParameterizedJobs(saved *jobsFile) error {
	manifest := embeddedJobScriptManifest()
	for i := range saved.Jobs {
		job := &saved.Jobs[i]
		legacyKind, exists := storedJobStringMetadata(job, manifest.LegacyKindField)
		definition, known := manifest.LegacyKinds[legacyKind]
		if !exists || !known {
			return fmt.Errorf("saved job %q has an unsupported type", job.ID)
		}
		script := embeddedStarterJobScript(definition.ScriptName)
		for _, replacement := range definition.Replacements {
			value, exists := storedJobStringMetadata(job, replacement.Field)
			value = strings.TrimSpace(value)
			if !exists || strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) < replacement.MinLength || (replacement.MaxLength > 0 && utf8.RuneCountInString(value) > replacement.MaxLength) {
				return fmt.Errorf("saved job %q has an invalid legacy field", job.ID)
			}
			if replacement.Token == "" || strings.Count(script, replacement.Token) != 1 {
				return fmt.Errorf("saved job %q has an invalid script migration template", job.ID)
			}
			script = strings.Replace(script, replacement.Token, shellQuote(value), 1)
			delete(job.Extra, replacement.Field)
		}
		job.Script = script
		delete(job.Extra, manifest.LegacyKindField)
	}
	saved.Version = jobsFileVersion
	return nil
}

// refreshOutdatedStarterScripts updates only exact historical starter-source
// copies that use retired job environment contracts or helpers. User-edited
// scripts do not match these fingerprints and remain untouched.
func refreshOutdatedStarterScripts(saved *jobsFile) {
	manifest := embeddedJobScriptManifest()
	starters := make(map[string]starterJobDefinition, len(manifest.Starters))
	for _, starter := range manifest.Starters {
		starters[starter.ID] = starter
	}
	for i := range saved.Jobs {
		starter, exists := starters[saved.Jobs[i].ID]
		if exists {
			refreshOutdatedStarterScript(&saved.Jobs[i], starter)
		}
	}
}

func refreshOutdatedStarterScript(job *storedJob, starter starterJobDefinition) bool {
	if len(starter.PreviousScriptSHA256) == 0 {
		return false
	}
	scriptHash := fmt.Sprintf("%x", sha256.Sum256([]byte(job.Script)))
	for _, previousHash := range starter.PreviousScriptSHA256 {
		if scriptHash == previousHash {
			job.Script = embeddedStarterJobScript(starter.ScriptName)
			return true
		}
	}
	return false
}

func storedJobStringMetadata(job *storedJob, field string) (string, bool) {
	if job.Extra == nil || field == "" {
		return "", false
	}
	raw, exists := job.Extra[field]
	if !exists {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func validJobRunStatus(status string) bool {
	return status == jobStatusRunning || status == jobStatusHealthy || status == jobStatusUnhealthy || status == jobStatusFailed
}

func seededJobsFile(now time.Time) jobsFile {
	definitions := embeddedJobScriptManifest().Starters
	state := jobsFile{Version: jobsFileVersion, Jobs: make([]storedJob, 0, len(definitions))}
	for _, definition := range definitions {
		state.Jobs = append(state.Jobs, storedJob{
			ID: definition.ID, Name: definition.Name, Description: definition.Description,
			Script: embeddedStarterJobScript(definition.ScriptName), Enabled: true,
			Schedule: definition.Schedule, NextRunAt: nextJobRunAt(definition.Schedule, now),
			Runs: []storedJobRun{},
		})
	}
	return state
}

func writeJobsFile(path string, state jobsFile) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("saved jobs path is empty")
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode saved jobs: %w", err)
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create saved jobs folder: %w", err)
	}
	temporary, err := os.CreateTemp(dir, ".jobs-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary saved jobs file: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("set saved jobs permissions: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write saved jobs: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync saved jobs: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close saved jobs: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("replace saved jobs: %w", err)
	}
	return nil
}
