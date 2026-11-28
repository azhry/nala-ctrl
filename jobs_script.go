package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

//go:embed job_scripts/*.sh
var starterJobScripts embed.FS

func embeddedStarterJobScript(name string) string {
	data, err := starterJobScripts.ReadFile(filepath.ToSlash(filepath.Join("job_scripts", name)))
	if err != nil {
		panic(fmt.Sprintf("starter job script %q is missing: %v", name, err))
	}
	return string(data)
}

type jobScriptResult struct {
	status   string
	summary  string
	exitCode *int
	output   []string
}

type boundedScriptOutput struct {
	mu        sync.Mutex
	buffer    bytes.Buffer
	truncated bool
}

func (w *boundedScriptOutput) Write(value []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	const captureLimit = 8 * 1024 * 1024
	remaining := captureLimit - w.buffer.Len()
	if remaining > 0 {
		if len(value) > remaining {
			_, _ = w.buffer.Write(value[:remaining])
			w.truncated = true
		} else {
			_, _ = w.buffer.Write(value)
		}
	} else if len(value) > 0 {
		w.truncated = true
	}
	return len(value), nil
}

func (w *boundedScriptOutput) result() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.String(), w.truncated
}

func runJobScript(parent context.Context, script string, environment []string) jobScriptResult {
	if _, err := exec.LookPath("bash"); err != nil {
		return jobScriptResult{status: jobStatusFailed, summary: "Bash could not be found on PATH.", output: []string{"This job was not run because Bash could not be found on PATH."}}
	}
	ctx, cancel := context.WithTimeout(parent, jobRunTimeout)
	defer cancel()

	cmd := exec.Command("bash", "--noprofile", "--norc", "-s")
	cmd.Stdin = strings.NewReader(script)
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		cmd.Dir = home
	}
	cmd.Env = overlayJobEnvironment(os.Environ(), environment)
	prepareCommand(cmd)
	capture := &boundedScriptOutput{}
	cmd.Stdout = capture
	cmd.Stderr = capture

	if err := cmd.Start(); err != nil {
		return jobScriptResult{status: jobStatusFailed, summary: "Bash could not be started.", output: []string{"This job could not be started by Bash."}}
	}
	createdAt := jobProcessCreateTime(cmd.Process.Pid)
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	var runErr error
	select {
	case runErr = <-waited:
	case <-ctx.Done():
		_ = terminateProcessTree(int32(cmd.Process.Pid), createdAt)
		select {
		case runErr = <-waited:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			runErr = <-waited
		}
	}

	outputText, truncated := capture.result()
	output := splitJobOutput(outputText)
	if truncated {
		output = append(output, "Job output was truncated.")
	}
	exitCode := 0
	if runErr != nil {
		var exitError *exec.ExitError
		if errors.As(runErr, &exitError) {
			exitCode = exitError.ExitCode()
		} else {
			exitCode = -1
		}
	}
	if ctx.Err() != nil {
		if errors.Is(parent.Err(), context.Canceled) {
			exitCode = 130
			output = append(output, "Job stopped during app shutdown.")
		} else {
			exitCode = 124
			output = append(output, "Job exceeded its 10 minute run limit and was stopped.")
		}
	}
	if output == nil {
		output = []string{}
	}
	summary := firstJobSummary(output, exitCode)
	status := jobStatusHealthy
	if exitCode == 1 {
		status = jobStatusUnhealthy
	} else if exitCode != 0 {
		status = jobStatusFailed
	}
	return jobScriptResult{status: status, summary: summary, exitCode: &exitCode, output: output}
}

func splitJobOutput(value string) []string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	if value == "" {
		return nil
	}
	return strings.Split(value, "\n")
}

func firstJobSummary(output []string, exitCode int) string {
	for _, line := range output {
		line = strings.TrimSpace(line)
		if line != "" {
			if len(line) > 240 {
				line = line[:240]
			}
			return line
		}
	}
	if exitCode == 0 {
		return "The Bash script completed successfully."
	}
	return fmt.Sprintf("The Bash script exited with code %d.", exitCode)
}

func (s *JobScheduler) absorbJobScriptMarkers(jobID string, lines []string) ([]string, error) {
	if jobID != "minikube-port-forwards" {
		return lines, nil
	}
	var visible []string
	specs := make(map[string]portForwardSpec)
	var started []struct {
		id  string
		pid int32
	}
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "NALA_JOB_FORWARD_SPEC:"):
			encoded := strings.TrimPrefix(line, "NALA_JOB_FORWARD_SPEC:")
			data, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return visible, errors.New("the script returned an invalid saved port-forward definition")
			}
			var spec portForwardSpec
			if json.Unmarshal(data, &spec) != nil || !safeStoredPortForward(spec) {
				return visible, errors.New("the script returned an unsafe saved port-forward definition")
			}
			specs[spec.ID] = spec
		case strings.HasPrefix(line, "NALA_JOB_FORWARD_STARTED:"):
			parts := strings.SplitN(strings.TrimPrefix(line, "NALA_JOB_FORWARD_STARTED:"), ":", 2)
			if len(parts) != 2 {
				return visible, errors.New("the script returned an invalid port-forward process identity")
			}
			pid, err := strconv.ParseInt(parts[1], 10, 32)
			if err != nil || pid <= 0 {
				return visible, errors.New("the script returned an invalid port-forward process identity")
			}
			started = append(started, struct {
				id  string
				pid int32
			}{id: parts[0], pid: int32(pid)})
		default:
			visible = append(visible, line)
		}
	}
	if len(specs) == 0 && len(started) == 0 {
		return visible, nil
	}

	live, _ := s.discoverKubectlPortForwards()
	for _, launched := range started {
		matchCount := 0
		for _, forward := range live {
			if forward.Spec.ID == launched.id && forward.PID == launched.pid {
				matchCount++
				s.trackManagedForward(forward)
			}
		}
		if matchCount != 1 {
			return visible, errors.New("a started kubectl port-forward did not match one verified process")
		}
	}

	s.mu.Lock()
	saved := s.findJobLocked(jobID)
	if saved == nil {
		s.mu.Unlock()
		return visible, errors.New("the port-forward job was removed while it was running")
	}
	previous := append([]portForwardSpec(nil), saved.ForwardSpecs...)
	byID := make(map[string]portForwardSpec, len(previous)+len(specs))
	byPort := make(map[int]string, len(previous)+len(specs))
	for _, spec := range previous {
		byID[spec.ID] = spec
		byPort[spec.LocalPort] = spec.ID
	}
	for id, spec := range specs {
		if current, exists := byID[id]; exists && !reflect.DeepEqual(current, spec) {
			s.mu.Unlock()
			return visible, errors.New("the script changed a saved port-forward identity")
		}
		if existingID, exists := byPort[spec.LocalPort]; exists && existingID != spec.ID {
			s.mu.Unlock()
			return visible, errors.New("the script returned conflicting mappings for one local port")
		}
		byID[id] = spec
		byPort[spec.LocalPort] = id
	}
	saved.ForwardSpecs = make([]portForwardSpec, 0, len(byID))
	for _, spec := range byID {
		saved.ForwardSpecs = append(saved.ForwardSpecs, spec)
	}
	sort.Slice(saved.ForwardSpecs, func(i, j int) bool { return saved.ForwardSpecs[i].LocalPort < saved.ForwardSpecs[j].LocalPort })
	if err := writeJobsFile(s.path, s.state); err != nil {
		saved.ForwardSpecs = previous
		s.mu.Unlock()
		return visible, errors.New("the port-forward definitions could not be saved")
	}
	s.mu.Unlock()
	return visible, nil
}

func jobProcessCreateTime(pid int) int64 {
	processInfo, err := process.NewProcess(int32(pid))
	if err != nil {
		return 0
	}
	createdAt, err := processInfo.CreateTime()
	if err != nil || createdAt <= 0 {
		return 0
	}
	return createdAt
}

func overlayJobEnvironment(base, overrides []string) []string {
	names := make([]string, 0, len(base)+len(overrides))
	values := make(map[string]string, len(base)+len(overrides))
	keyFor := func(name string) string {
		if os.PathSeparator == '\\' {
			return strings.ToUpper(name)
		}
		return name
	}
	for _, entry := range append(append([]string(nil), base...), overrides...) {
		name, _, found := strings.Cut(entry, "=")
		if !found || name == "" {
			continue
		}
		key := keyFor(name)
		if _, exists := values[key]; !exists {
			names = append(names, name)
		}
		values[key] = entry
	}
	result := make([]string, 0, len(values))
	for _, name := range names {
		if entry, exists := values[keyFor(name)]; exists {
			result = append(result, entry)
		}
	}
	return result
}

func (s *JobScheduler) jobScriptEnvironment(jobID, jobName string) []string {
	environment := []string{
		"NALA_JOB_ID=" + jobID,
		"NALA_JOB_NAME=" + jobName,
		"NALA_JOB_STATE_DIR=" + filepath.Dir(s.path),
	}
	if executable, err := os.Executable(); err == nil {
		environment = append(environment, "NALA_JOB_EXECUTABLE="+executable)
	}
	if s.manager == nil {
		return s.addScriptIntegrationEnvironment(environment, jobID)
	}

	type target struct {
		project string
		url     string
	}
	targets := make([]target, 0)
	s.manager.mu.RLock()
	for _, service := range s.manager.services {
		if !strings.EqualFold(service.Name, "backend") || service.Port == nil || *service.Port < 1 || *service.Port > 65535 {
			continue
		}
		project, ok := s.manager.projects[service.ProjectID]
		if !ok || strings.ContainsAny(project.Name, "\t\r\n") {
			continue
		}
		targets = append(targets, target{project: project.Name, url: fmt.Sprintf("http://127.0.0.1:%d", *service.Port)})
	}
	s.manager.mu.RUnlock()
	sort.Slice(targets, func(i, j int) bool {
		if strings.EqualFold(targets[i].project, targets[j].project) {
			return targets[i].url < targets[j].url
		}
		return strings.ToLower(targets[i].project) < strings.ToLower(targets[j].project)
	})
	var encoded strings.Builder
	for _, item := range targets {
		encoded.WriteString(item.project)
		encoded.WriteByte('\t')
		encoded.WriteString(item.url)
		encoded.WriteByte('\n')
	}
	environment = append(environment, "NALA_JOB_HEALTH_TARGETS="+encoded.String())
	return s.addScriptIntegrationEnvironment(environment, jobID)
}

func (s *JobScheduler) addScriptIntegrationEnvironment(environment []string, jobID string) []string {
	switch jobID {
	case "minikube-port-forwards":
		s.mu.RLock()
		job := s.findJobLocked(jobID)
		var saved []portForwardSpec
		if job != nil {
			saved = append([]portForwardSpec(nil), job.ForwardSpecs...)
		}
		s.mu.RUnlock()
		if saved == nil {
			saved = []portForwardSpec{}
		}
		live, issues := s.discoverKubectlPortForwards()
		liveJSON := make([]livePortForward, len(live))
		copy(liveJSON, live)
		if liveJSON == nil {
			liveJSON = []livePortForward{}
		}
		if data, err := json.Marshal(saved); err == nil {
			environment = append(environment, "NALA_JOB_SAVED_FORWARD_SPECS="+string(data))
		}
		if data, err := json.Marshal(liveJSON); err == nil {
			environment = append(environment, "NALA_JOB_LIVE_FORWARD_RECORDS="+string(data))
		}
		if len(issues) > 0 {
			environment = append(environment, "NALA_JOB_FORWARD_DISCOVERY_ERRORS="+strings.Join(issues, "\n"))
		}
	case "openchamber-free-usage":
		listeners, err := findOpenChamberListenerCandidates()
		if err != nil {
			return environment
		}
		var encoded strings.Builder
		for _, listener := range listeners {
			fmt.Fprintf(&encoded, "%d\t%d\t%s\n", listener.pid, listener.createTime, listener.address)
		}
		environment = append(environment, "NALA_JOB_OPENCHAMBER_LISTENERS="+encoded.String())
	}
	return environment
}
