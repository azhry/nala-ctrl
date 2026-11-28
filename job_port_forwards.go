package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

const (
	portForwardReadyTimeout = 8 * time.Second
	portForwardStopTimeout  = 5 * time.Second
)

type portForwardSpec struct {
	ID         string   `json:"id"`
	Executable string   `json:"executable"`
	Args       []string `json:"args"`
	WorkingDir string   `json:"workingDir"`
	LocalPort  int      `json:"localPort"`
	RemotePort int      `json:"remotePort"`
	Addresses  []string `json:"addresses"`
}

type livePortForward struct {
	Spec       portForwardSpec `json:"spec"`
	PID        int32           `json:"pid"`
	CreateTime int64           `json:"createTime"`
}

type managedForward struct {
	spec       portForwardSpec
	pid        int32
	createTime int64
	done       chan struct{}
}

func parseKubectlPortForward(executable string, args []string, workingDir string) (portForwardSpec, error) {
	if executable == "" || workingDir == "" {
		return portForwardSpec{}, errors.New("executable or working directory is unknown")
	}
	base := strings.ToLower(filepath.Base(executable))
	if base != "kubectl" && base != "kubectl.exe" {
		return portForwardSpec{}, errors.New("process is not the kubectl executable")
	}
	resolvedExecutable, err := filepath.Abs(executable)
	if err != nil {
		return portForwardSpec{}, errors.New("kubectl executable path is invalid")
	}
	resolvedWorkingDir, err := filepath.Abs(workingDir)
	if err != nil {
		return portForwardSpec{}, errors.New("kubectl working directory is invalid")
	}
	commandIndex := -1
	for i, arg := range args {
		if arg == "port-forward" {
			if commandIndex != -1 {
				return portForwardSpec{}, errors.New("port-forward command is ambiguous")
			}
			commandIndex = i
		}
	}
	if commandIndex < 0 {
		return portForwardSpec{}, errors.New("port-forward command is missing")
	}

	var resource string
	var mapping string
	addresses := []string{"127.0.0.1", "::1"}
	forwardArgs := append([]string(nil), args...)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if i == commandIndex {
			continue
		}
		name, value, hasEquals := strings.Cut(arg, "=")
		if strings.HasPrefix(arg, "-") {
			switch name {
			case "--address":
				if !hasEquals {
					if i+1 >= len(args) {
						return portForwardSpec{}, errors.New("address flag value is missing")
					}
					i++
					value = args[i]
				}
				parsed, err := parseLoopbackAddresses(value)
				if err != nil {
					return portForwardSpec{}, err
				}
				addresses = parsed
			case "--namespace", "-n", "--context", "--kubeconfig", "--pod-running-timeout", "--request-timeout":
				if !hasEquals {
					if i+1 >= len(args) {
						return portForwardSpec{}, fmt.Errorf("%s flag value is missing", name)
					}
					i++
					value = args[i]
				}
				if strings.TrimSpace(value) == "" || strings.ContainsRune(value, '\x00') {
					return portForwardSpec{}, fmt.Errorf("%s flag value is invalid", name)
				}
				if name == "--pod-running-timeout" || name == "--request-timeout" {
					if _, err := time.ParseDuration(value); err != nil {
						return portForwardSpec{}, fmt.Errorf("%s flag value is invalid", name)
					}
				}
			default:
				return portForwardSpec{}, errors.New("kubectl command contains an unsupported flag")
			}
			continue
		}
		if i < commandIndex {
			return portForwardSpec{}, errors.New("kubectl global arguments are ambiguous")
		}
		if resource == "" {
			resource = arg
		} else if mapping == "" {
			mapping = arg
		} else {
			return portForwardSpec{}, errors.New("kubectl port-forward has an unsupported number of targets")
		}
	}
	if !safeForwardResource(resource) {
		return portForwardSpec{}, errors.New("kubectl port-forward target is invalid")
	}
	localPort, remotePort, err := parseForwardPortMapping(mapping)
	if err != nil {
		return portForwardSpec{}, err
	}
	if runtime.GOOS == "windows" {
		resolvedExecutable = filepath.Clean(resolvedExecutable)
	}
	identifier := sha256.Sum256([]byte(strings.Join([]string{
		resolvedExecutable, resolvedWorkingDir, strings.Join(forwardArgs, "\x00"),
	}, "\x00")))
	spec := portForwardSpec{
		ID: "forward-" + hex.EncodeToString(identifier[:]), Executable: resolvedExecutable,
		Args: forwardArgs, WorkingDir: resolvedWorkingDir, LocalPort: localPort,
		RemotePort: remotePort, Addresses: addresses,
	}
	return spec, nil
}

func parseLoopbackAddresses(value string) ([]string, error) {
	parts := strings.Split(value, ",")
	if len(parts) == 0 {
		return nil, errors.New("kubectl port-forward must bind to a loopback address")
	}
	seen := make(map[string]bool, len(parts))
	addresses := make([]string, 0, len(parts))
	for _, part := range parts {
		address := strings.TrimSpace(part)
		ip := net.ParseIP(address)
		if ip == nil || !ip.IsLoopback() {
			return nil, errors.New("kubectl port-forward must bind only to loopback addresses")
		}
		canonical := ip.String()
		if !seen[canonical] {
			seen[canonical] = true
			addresses = append(addresses, canonical)
		}
	}
	return addresses, nil
}

func parseForwardPortMapping(value string) (int, int, error) {
	parts := strings.Split(value, ":")
	if len(parts) == 1 {
		parts = []string{parts[0], parts[0]}
	}
	if len(parts) != 2 {
		return 0, 0, errors.New("kubectl port-forward must contain one local-to-remote port mapping")
	}
	localPort, localErr := strconv.Atoi(parts[0])
	remotePort, remoteErr := strconv.Atoi(parts[1])
	if localErr != nil || remoteErr != nil || localPort < 1 || localPort > 65535 || remotePort < 1 || remotePort > 65535 {
		return 0, 0, errors.New("kubectl port-forward mapping must use fixed ports from 1 to 65535")
	}
	return localPort, remotePort, nil
}

func safeForwardResource(resource string) bool {
	if resource == "" || strings.HasPrefix(resource, "-") || strings.ContainsAny(resource, " \t\r\n\x00") {
		return false
	}
	if strings.Count(resource, "/") > 1 || strings.Contains(resource, "..") {
		return false
	}
	for _, value := range resource {
		if (value >= 'a' && value <= 'z') || (value >= 'A' && value <= 'Z') || (value >= '0' && value <= '9') || strings.ContainsRune("._/-", value) {
			continue
		}
		return false
	}
	return true
}

func (s *JobScheduler) discoverKubectlPortForwards() ([]livePortForward, []string) {
	processes, err := process.Processes()
	if err != nil {
		return nil, []string{"The local port-forward process list could not be inspected."}
	}
	var forwards []livePortForward
	var issues []string
	for _, proc := range processes {
		args, err := proc.CmdlineSlice()
		if err != nil || len(args) == 0 {
			continue
		}
		commandIndex := -1
		for i, arg := range args {
			if arg == "port-forward" {
				commandIndex = i
				break
			}
		}
		if commandIndex < 0 {
			continue
		}
		executable, err := proc.Exe()
		if err != nil {
			issues = append(issues, "A port-forward command could not be identified safely.")
			continue
		}
		workingDir, err := proc.Cwd()
		if err != nil {
			issues = append(issues, "A port-forward working directory could not be verified.")
			continue
		}
		argv := args
		if len(argv) > 0 && strings.EqualFold(filepath.Base(argv[0]), filepath.Base(executable)) {
			argv = argv[1:]
		}
		spec, err := parseKubectlPortForward(executable, argv, workingDir)
		if err != nil {
			issues = append(issues, "A port-forward command could not be established uniquely and was left untouched.")
			continue
		}
		created, err := proc.CreateTime()
		if err != nil || created <= 0 {
			issues = append(issues, "A port-forward process start time could not be verified and it was left untouched.")
			continue
		}
		forwards = append(forwards, livePortForward{Spec: spec, PID: proc.Pid, CreateTime: created})
	}
	if len(issues) > 0 {
		return forwards, dedupeJobOutput(issues)
	}
	ports := make(map[int]string, len(forwards))
	ids := make(map[string]bool, len(forwards))
	for _, forward := range forwards {
		if previous, exists := ports[forward.Spec.LocalPort]; exists && previous != forward.Spec.ID {
			issues = append(issues, fmt.Sprintf("Local port %d has multiple port-forward identities; none were changed.", forward.Spec.LocalPort))
		}
		if ids[forward.Spec.ID] {
			issues = append(issues, "A port-forward command has multiple matching process identities; it was left untouched.")
		}
		ports[forward.Spec.LocalPort] = forward.Spec.ID
		ids[forward.Spec.ID] = true
	}
	return forwards, dedupeJobOutput(issues)
}

func dedupeJobOutput(lines []string) []string {
	seen := make(map[string]bool, len(lines))
	result := make([]string, 0, len(lines))
	for _, line := range lines {
		if line != "" && !seen[line] {
			seen[line] = true
			result = append(result, line)
		}
	}
	return result
}

func portForwardHealthy(spec portForwardSpec) bool {
	target := func(address string) string {
		return net.JoinHostPort(address, strconv.Itoa(spec.LocalPort))
	}
	if spec.RemotePort == mongoWireProtocolPort {
		for _, address := range spec.Addresses {
			if probeMongoHello(target(address), mongoHelloTimeout) == nil {
				return true
			}
		}
		return false
	}
	for _, address := range spec.Addresses {
		connection, err := net.DialTimeout("tcp", target(address), 500*time.Millisecond)
		if err == nil {
			_ = connection.Close()
			return true
		}
	}
	return false
}

func safeStoredPortForward(spec portForwardSpec) bool {
	if spec.ID == "" || spec.LocalPort < 1 || spec.LocalPort > 65535 || spec.RemotePort < 1 || spec.RemotePort > 65535 || spec.Executable == "" || spec.WorkingDir == "" {
		return false
	}
	if !filepath.IsAbs(spec.Executable) || !filepath.IsAbs(spec.WorkingDir) || len(spec.Addresses) == 0 {
		return false
	}
	parsed, err := parseKubectlPortForward(spec.Executable, spec.Args, spec.WorkingDir)
	if err != nil || parsed.ID != spec.ID || parsed.LocalPort != spec.LocalPort || parsed.RemotePort != spec.RemotePort || !stringSlicesEqual(parsed.Addresses, spec.Addresses) {
		return false
	}
	for _, address := range spec.Addresses {
		ip := net.ParseIP(address)
		if ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	return true
}

func (s *JobScheduler) stopPortForward(forward livePortForward) error {
	if !portForwardIdentityMatches(forward) {
		return errors.New("port-forward process identity changed")
	}
	s.forwardsMu.Lock()
	managed := s.forwards[forward.Spec.ID]
	s.forwardsMu.Unlock()
	if managed != nil {
		if managed.pid != forward.PID || managed.createTime != forward.CreateTime {
			return errors.New("managed port-forward process changed")
		}
		if portForwardIdentityMatches(livePortForward{Spec: managed.spec, PID: managed.pid, CreateTime: managed.createTime}) {
			proc, err := process.NewProcess(managed.pid)
			if err != nil {
				return err
			}
			if !portForwardIdentityMatches(forward) {
				return errors.New("port-forward process identity changed")
			}
			if err := proc.Kill(); err != nil {
				return err
			}
		}
		select {
		case <-managed.done:
		case <-time.After(portForwardStopTimeout):
			return errors.New("managed port-forward did not stop")
		}
		return nil
	}
	proc, err := process.NewProcess(forward.PID)
	if err != nil {
		return err
	}
	if !portForwardIdentityMatches(forward) {
		return errors.New("port-forward process identity changed")
	}
	if err := proc.Kill(); err != nil {
		return err
	}
	deadline := time.Now().Add(portForwardStopTimeout)
	for time.Now().Before(deadline) {
		if !portForwardIdentityMatches(forward) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("port-forward process did not stop")
}

func portForwardIdentityMatches(forward livePortForward) bool {
	if !processIdentityMatches(forward.PID, forward.CreateTime) {
		return false
	}
	proc, err := process.NewProcess(forward.PID)
	if err != nil {
		return false
	}
	executable, err := proc.Exe()
	if err != nil || !sameProcessPath(executable, forward.Spec.Executable) {
		return false
	}
	workingDir, err := proc.Cwd()
	if err != nil || !sameProcessPath(workingDir, forward.Spec.WorkingDir) {
		return false
	}
	args, err := proc.CmdlineSlice()
	if err != nil || len(args) == 0 {
		return false
	}
	if strings.EqualFold(filepath.Base(args[0]), filepath.Base(executable)) {
		args = args[1:]
	}
	return stringSlicesEqual(args, forward.Spec.Args)
}

func stringSlicesEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func (s *JobScheduler) stopManagedForwards() {
	s.forwardsMu.Lock()
	forwards := make(map[string]*managedForward, len(s.forwards))
	for id, managed := range s.forwards {
		forwards[id] = managed
	}
	s.forwardsMu.Unlock()
	for _, managed := range forwards {
		if portForwardIdentityMatches(livePortForward{Spec: managed.spec, PID: managed.pid, CreateTime: managed.createTime}) {
			if proc, err := process.NewProcess(managed.pid); err == nil && processIdentityMatches(managed.pid, managed.createTime) {
				_ = proc.Kill()
			}
		}
	}
	for _, managed := range forwards {
		select {
		case <-managed.done:
		case <-time.After(portForwardStopTimeout):
		}
	}
}

func (s *JobScheduler) trackManagedForward(forward livePortForward) {
	if !portForwardIdentityMatches(forward) {
		return
	}
	s.forwardsMu.Lock()
	if existing := s.forwards[forward.Spec.ID]; existing != nil {
		if existing.pid == forward.PID && existing.createTime == forward.CreateTime {
			s.forwardsMu.Unlock()
			return
		}
		if processIdentityMatches(existing.pid, existing.createTime) {
			s.forwardsMu.Unlock()
			return
		}
	}
	managed := &managedForward{spec: forward.Spec, pid: forward.PID, createTime: forward.CreateTime, done: make(chan struct{})}
	s.forwards[forward.Spec.ID] = managed
	s.forwardsMu.Unlock()
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for processIdentityMatches(managed.pid, managed.createTime) {
			<-ticker.C
		}
		close(managed.done)
		s.forwardsMu.Lock()
		if s.forwards[forward.Spec.ID] == managed {
			delete(s.forwards, forward.Spec.ID)
		}
		s.forwardsMu.Unlock()
	}()
}
