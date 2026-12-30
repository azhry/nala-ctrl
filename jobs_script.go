package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

//go:embed job_scripts/*
var starterJobScripts embed.FS

func embeddedJobScriptManifest() jobScriptManifest {
	data, err := starterJobScripts.ReadFile("job_scripts/jobs.json")
	if err != nil {
		panic(fmt.Sprintf("starter job manifest is missing: %v", err))
	}
	var manifest jobScriptManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		panic(fmt.Sprintf("starter job manifest is invalid: %v", err))
	}
	return manifest
}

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
	mu          sync.Mutex
	buffer      bytes.Buffer
	truncated   bool
	markerLine  []byte
	pendingPIDs []int32
	markerError bool
	verifyChild func(int32) bool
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
	for _, character := range value {
		if character == '\n' {
			line := strings.TrimSuffix(string(w.markerLine), "\r")
			if strings.HasPrefix(line, scriptChildMarkerPrefix) {
				pidText := strings.TrimPrefix(line, scriptChildMarkerPrefix)
				pid, err := strconv.ParseInt(pidText, 10, 32)
				if err != nil || pid <= 4 {
					w.markerError = true
				} else if w.verifyChild == nil {
					w.pendingPIDs = append(w.pendingPIDs, int32(pid))
				} else if !w.verifyChild(int32(pid)) {
					w.markerError = true
				}
			}
			w.markerLine = w.markerLine[:0]
			continue
		}
		if len(w.markerLine) < len(scriptChildMarkerPrefix)+16 {
			w.markerLine = append(w.markerLine, character)
		} else {
			w.markerLine = w.markerLine[:0]
		}
	}
	return len(value), nil
}

func (w *boundedScriptOutput) setVerifier(verify func(int32) bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.verifyChild = verify
	for _, pid := range w.pendingPIDs {
		if verify == nil || !verify(pid) {
			w.markerError = true
		}
	}
	w.pendingPIDs = nil
}

func (w *boundedScriptOutput) result() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if strings.HasPrefix(string(w.markerLine), scriptChildMarkerPrefix) {
		w.markerError = true
	}
	return w.buffer.String(), w.truncated
}

const scriptChildMarkerPrefix = "NALA_SCRIPT_CHILD:"

func jobBashExecutable() (string, error) {
	if runtime.GOOS != "windows" {
		return exec.LookPath("bash")
	}

	candidates := make([]string, 0, 8)
	if path, err := exec.LookPath("bash"); err == nil {
		candidates = append(candidates, path)
	}
	if gitPath, err := exec.LookPath("git"); err == nil {
		gitDir := filepath.Dir(gitPath)
		switch strings.ToLower(filepath.Base(gitDir)) {
		case "cmd":
			candidates = append(candidates, filepath.Join(filepath.Dir(gitDir), "bin", "bash.exe"))
		case "bin":
			candidates = append(candidates, filepath.Join(gitDir, "bash.exe"))
		}
	}
	roots := []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")}
	if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
		roots = append(roots, filepath.Join(localAppData, "Programs"))
	}
	for _, root := range roots {
		if root != "" {
			candidates = append(candidates, filepath.Join(root, "Git", "bin", "bash.exe"))
		}
	}

	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		candidate, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		key := strings.ToLower(filepath.Clean(candidate))
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		if isWindowsWSLBashLauncher(candidate) {
			continue
		}
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if isMSYSBash(candidate) {
			return candidate, nil
		}
	}
	return "", errors.New("Git Bash for Windows could not be found")
}

func isWindowsWSLBashLauncher(candidate string) bool {
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		systemRoot = os.Getenv("WINDIR")
	}
	if systemRoot != "" && strings.EqualFold(filepath.Clean(candidate), filepath.Clean(filepath.Join(systemRoot, "System32", "bash.exe"))) {
		return true
	}
	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData != "" && strings.EqualFold(filepath.Clean(candidate), filepath.Clean(filepath.Join(localAppData, "Microsoft", "WindowsApps", "bash.exe"))) {
		return true
	}
	return false
}

func isMSYSBash(candidate string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, candidate, "--noprofile", "--norc", "-c", `case "${OSTYPE:-}" in msys*|cygwin*) exit 0;; *) exit 1;; esac`)
	prepareCommand(cmd)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run() == nil
}

func runJobScript(parent context.Context, script string, environment []string, verifyChild func(int32, int32, int64) bool) jobScriptResult {
	bashExecutable, err := jobBashExecutable()
	if err != nil {
		summary := "Bash could not be found on PATH."
		if runtime.GOOS == "windows" {
			summary = "Git Bash for Windows could not be found. Install Git for Windows or add its Bash executable to the app PATH."
		}
		return jobScriptResult{status: jobStatusFailed, summary: summary, output: []string{"This job was not run because " + summary}}
	}
	ctx, cancel := context.WithTimeout(parent, jobRunTimeout)
	defer cancel()

	cmd := exec.Command(bashExecutable, "--noprofile", "--norc", "-s")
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
	if verifyChild != nil {
		capture.setVerifier(func(childPID int32) bool {
			return verifyChild(int32(cmd.Process.Pid), childPID, createdAt)
		})
	}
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
	if capture.markerError {
		exitCode := 2
		return jobScriptResult{status: jobStatusFailed, summary: "A script child process could not be verified safely.", exitCode: &exitCode, output: append(output, "A script child process could not be verified safely.")}
	}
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
	if exitCode != 0 {
		for _, line := range output {
			line = strings.TrimSpace(line)
			if line != "" && strings.Contains(line, "NOT HEALTHY") {
				if len(line) > 240 {
					line = line[:240]
				}
				return line
			}
		}
	}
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

func stripManagedScriptChildMarkers(lines []string) ([]string, error) {
	visible := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(line, scriptChildMarkerPrefix) {
			pidText := strings.TrimPrefix(line, scriptChildMarkerPrefix)
			pid, err := strconv.ParseInt(pidText, 10, 32)
			if err != nil || pid <= 4 {
				return visible, errors.New("a script child process marker was invalid")
			}
			continue
		}
		visible = append(visible, line)
	}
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
	if s.manager != nil {
		type workspaceService struct {
			projectName string
			serviceName string
			port        string
		}
		services := make([]workspaceService, 0)
		s.manager.mu.RLock()
		for _, service := range s.manager.services {
			project, ok := s.manager.projects[service.ProjectID]
			if !ok {
				continue
			}
			if strings.ContainsAny(project.Name+service.Name, "\t\r\n") {
				continue
			}
			port := ""
			if service.Port != nil {
				port = strconv.Itoa(*service.Port)
			}
			services = append(services, workspaceService{projectName: project.Name, serviceName: service.Name, port: port})
		}
		s.manager.mu.RUnlock()
		sort.Slice(services, func(i, j int) bool {
			if strings.EqualFold(services[i].projectName, services[j].projectName) {
				if strings.EqualFold(services[i].serviceName, services[j].serviceName) {
					return services[i].port < services[j].port
				}
				return strings.ToLower(services[i].serviceName) < strings.ToLower(services[j].serviceName)
			}
			return strings.ToLower(services[i].projectName) < strings.ToLower(services[j].projectName)
		})
		var snapshot strings.Builder
		for _, service := range services {
			fmt.Fprintf(&snapshot, "%s\t%s\t%s\n", service.projectName, service.serviceName, service.port)
		}
		environment = append(environment, "NALA_JOB_WORKSPACE_SERVICES="+snapshot.String())
	}
	return environment
}
