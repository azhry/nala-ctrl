package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"

	"github.com/shirou/gopsutil/v4/process"
)

type jobForwardHelperRequest struct {
	Spec       portForwardSpec `json:"spec"`
	PID        int32           `json:"pid"`
	CreateTime int64           `json:"createTime,omitempty"`
}

type jobForwardHelperIdentity struct {
	PID        int32 `json:"pid"`
	CreateTime int64 `json:"createTime"`
}

func runJobHelperCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) (handled bool, exitCode int) {
	if len(args) < 2 || args[0] != "job" {
		return false, 0
	}
	switch args[1] {
	case "openchamber-guard":
		if len(args) != 5 {
			fmt.Fprintln(stderr, "usage: nala-ctrl internal job openchamber-guard <pid> <created-at> <loopback-address>")
			return true, 2
		}
		pid, pidErr := strconv.ParseInt(args[2], 10, 32)
		created, createdErr := strconv.ParseInt(args[3], 10, 64)
		if pidErr != nil || pid <= 0 || createdErr != nil || created <= 0 || !openChamberListenerStillOwned(openChamberListener{pid: int32(pid), createTime: created, address: args[4]}) {
			fmt.Fprintln(stderr, "the verified OpenChamber loopback listener changed")
			return true, 1
		}
		return true, 0
	case "kubectl-forward-owners":
		if len(args) != 3 {
			fmt.Fprintln(stderr, "usage: nala-ctrl internal job kubectl-forward-owners <local-port>")
			return true, 2
		}
		port, err := strconv.Atoi(args[2])
		if err != nil || port < 1 || port > 65535 {
			fmt.Fprintln(stderr, "local port is invalid")
			return true, 2
		}
		owners, err := findPortOwners(port)
		if err != nil {
			fmt.Fprintln(stderr, "local port owners could not be inspected")
			return true, 2
		}
		if err := json.NewEncoder(stdout).Encode(owners); err != nil {
			fmt.Fprintln(stderr, "local port owners could not be returned")
			return true, 2
		}
		return true, 0
	case "kubectl-forward-port-free":
		if len(args) != 3 {
			fmt.Fprintln(stderr, "usage: nala-ctrl internal job kubectl-forward-port-free <local-port>")
			return true, 2
		}
		port, err := strconv.Atoi(args[2])
		if err != nil || port < 1 || port > 65535 {
			fmt.Fprintln(stderr, "local port is invalid")
			return true, 2
		}
		owners, err := findPortOwners(port)
		if err != nil {
			fmt.Fprintln(stderr, "local port owners could not be inspected")
			return true, 2
		}
		if len(owners) != 0 {
			return true, 1
		}
		return true, 0
	case "kubectl-forward-find":
		if len(args) != 2 {
			fmt.Fprintln(stderr, "usage: nala-ctrl internal job kubectl-forward-find")
			return true, 2
		}
		var request jobForwardHelperRequest
		if err := decodeJobForwardHelperRequest(stdin, &request); err != nil {
			fmt.Fprintln(stderr, "port-forward request is invalid")
			return true, 2
		}
		if !safeStoredPortForward(request.Spec) {
			fmt.Fprintln(stderr, "port-forward definition is unsafe")
			return true, 2
		}
		forwards, _ := (&JobScheduler{}).discoverKubectlPortForwards()
		var matches []livePortForward
		for _, forward := range forwards {
			if reflect.DeepEqual(forward.Spec, request.Spec) && portForwardIdentityMatches(forward) {
				matches = append(matches, forward)
			}
		}
		if len(matches) == 0 {
			return true, 1
		}
		if len(matches) != 1 {
			fmt.Fprintln(stderr, "port-forward process identity is ambiguous")
			return true, 2
		}
		identity := jobForwardHelperIdentity{PID: matches[0].PID, CreateTime: matches[0].CreateTime}
		if err := json.NewEncoder(stdout).Encode(identity); err != nil {
			fmt.Fprintln(stderr, "port-forward process identity could not be returned")
			return true, 2
		}
		return true, 0
	case "kubectl-forward-ready":
		if len(args) != 2 {
			fmt.Fprintln(stderr, "usage: nala-ctrl internal job kubectl-forward-ready")
			return true, 2
		}
		var request jobForwardHelperRequest
		if err := decodeJobForwardHelperRequest(stdin, &request); err != nil {
			fmt.Fprintln(stderr, "port-forward request is invalid")
			return true, 2
		}
		if !safeStoredPortForward(request.Spec) || request.PID <= 0 {
			fmt.Fprintln(stderr, "port-forward definition is unsafe")
			return true, 2
		}
		created := request.CreateTime
		if created == 0 {
			proc, err := newProcessForJob(request.PID)
			if err != nil {
				return true, 1
			}
			created, err = proc.CreateTime()
			if err != nil || created <= 0 {
				return true, 1
			}
		}
		live := livePortForward{Spec: request.Spec, PID: request.PID, CreateTime: created}
		if !portForwardIdentityMatches(live) {
			return true, 1
		}
		owners, err := findPortOwners(request.Spec.LocalPort)
		if err != nil || len(owners) != 1 || owners[0].PID != request.PID || !portForwardHealthy(request.Spec) {
			return true, 1
		}
		return true, 0
	case "kubectl-forward-stop":
		if len(args) != 2 {
			fmt.Fprintln(stderr, "usage: nala-ctrl internal job kubectl-forward-stop")
			return true, 2
		}
		var request jobForwardHelperRequest
		if err := decodeJobForwardHelperRequest(stdin, &request); err != nil {
			fmt.Fprintln(stderr, "port-forward request is invalid")
			return true, 2
		}
		if !safeStoredPortForward(request.Spec) || request.PID <= 0 {
			fmt.Fprintln(stderr, "port-forward identity is unsafe")
			return true, 2
		}
		if request.CreateTime == 0 {
			proc, err := process.NewProcess(request.PID)
			if err != nil {
				return true, 1
			}
			request.CreateTime, err = proc.CreateTime()
			if err != nil || request.CreateTime <= 0 {
				return true, 1
			}
		}
		scheduler := &JobScheduler{forwards: make(map[string]*managedForward)}
		if err := scheduler.stopPortForward(livePortForward{Spec: request.Spec, PID: request.PID, CreateTime: request.CreateTime}); err != nil {
			fmt.Fprintln(stderr, "port-forward process identity changed or could not be stopped safely")
			return true, 1
		}
		return true, 0
	default:
		fmt.Fprintln(stderr, "unsupported internal job helper")
		return true, 2
	}
}

func decodeJobForwardHelperRequest(reader io.Reader, target *jobForwardHelperRequest) error {
	decoder := json.NewDecoder(io.LimitReader(reader, 128*1024))
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("request contains trailing data")
	}
	return nil
}

func newProcessForJob(pid int32) (*process.Process, error) {
	return process.NewProcess(pid)
}
