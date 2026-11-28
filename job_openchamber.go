package main

import (
	"errors"
	"net"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	gopsutilnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
)

type openChamberListener struct {
	pid        int32
	createTime int64
	address    string
}

func findOpenChamberListenerCandidates() ([]openChamberListener, error) {
	connections, err := gopsutilnet.Connections("tcp")
	if err != nil {
		return nil, errors.New("could not inspect local TCP listeners")
	}

	listeners := make(map[string]openChamberListener)
	for _, connection := range connections {
		if connection.Status != "LISTEN" || connection.Pid <= 0 || connection.Laddr.Port == 0 {
			continue
		}
		ip := net.ParseIP(connection.Laddr.IP)
		if ip == nil || !ip.IsLoopback() {
			continue
		}
		createTime, ok := openChamberDesktopProcessCreateTime(connection.Pid)
		if !ok {
			continue
		}
		key := strconv.FormatInt(int64(connection.Pid), 10) + ":" + strconv.FormatUint(uint64(connection.Laddr.Port), 10)
		address := net.JoinHostPort(ip.String(), strconv.FormatUint(uint64(connection.Laddr.Port), 10))
		listener, exists := listeners[key]
		if !exists || ip.To4() != nil && strings.HasPrefix(listener.address, "[::1]:") {
			listeners[key] = openChamberListener{pid: connection.Pid, createTime: createTime, address: address}
		}
	}
	if len(listeners) == 0 {
		return nil, errors.New("no OpenChamber loopback listener was found")
	}

	keys := make([]string, 0, len(listeners))
	for key := range listeners {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	candidates := make([]openChamberListener, 0, len(keys))
	for _, key := range keys {
		listener := listeners[key]
		if openChamberListenerStillOwned(listener) {
			candidates = append(candidates, listener)
		}
	}
	if len(candidates) == 0 {
		return nil, errors.New("no verified OpenChamber loopback listener was found")
	}
	return candidates, nil
}

func openChamberListenerStillOwned(target openChamberListener) bool {
	createTime, ok := openChamberDesktopProcessCreateTime(target.pid)
	if !ok || createTime != target.createTime {
		return false
	}
	targetIPText, targetPortText, err := net.SplitHostPort(target.address)
	if err != nil {
		return false
	}
	targetIP := net.ParseIP(targetIPText)
	targetPort, err := strconv.ParseUint(targetPortText, 10, 16)
	if targetIP == nil || !targetIP.IsLoopback() || err != nil {
		return false
	}
	connections, err := gopsutilnet.Connections("tcp")
	if err != nil {
		return false
	}
	found := false
	for _, connection := range connections {
		if connection.Status != "LISTEN" || uint64(connection.Laddr.Port) != targetPort {
			continue
		}
		ip := net.ParseIP(connection.Laddr.IP)
		if ip == nil || !ip.IsLoopback() || !ip.Equal(targetIP) {
			continue
		}
		if connection.Pid != target.pid {
			return false
		}
		found = true
	}
	if !found {
		return false
	}
	createTime, ok = openChamberDesktopProcessCreateTime(target.pid)
	return ok && createTime == target.createTime
}

func openChamberDesktopProcessCreateTime(pid int32) (int64, bool) {
	candidate, err := process.NewProcess(pid)
	if err != nil {
		return 0, false
	}
	name, err := candidate.Name()
	if err != nil || !isOpenChamberExecutable(name) {
		return 0, false
	}
	executable, err := candidate.Exe()
	if err != nil || !isOpenChamberExecutable(executable) {
		return 0, false
	}
	createTime, err := candidate.CreateTime()
	if err != nil || createTime <= 0 {
		return 0, false
	}
	return createTime, true
}

func isOpenChamberExecutable(value string) bool {
	name := strings.ToLower(filepath.Base(strings.TrimSpace(value)))
	return name == "openchamber" || name == "openchamber.exe"
}
