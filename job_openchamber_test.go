package main

import (
	"os/exec"
	"strings"
	"testing"
)

func TestOpenChamberExecutableNameIsExact(t *testing.T) {
	for _, name := range []string{"OpenChamber", "OpenChamber.exe", `/opt/OpenChamber`, `C:\\Program Files\\OpenChamber.exe`} {
		if !isOpenChamberExecutable(name) {
			t.Errorf("%q was not recognized as OpenChamber", name)
		}
	}
	for _, name := range []string{"openchamber-helper", "OpenChamber Beta.exe", "other.exe"} {
		if isOpenChamberExecutable(name) {
			t.Errorf("%q was incorrectly recognized as OpenChamber", name)
		}
	}
}

func TestStarterJobScriptsAreEmbeddedBashSource(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("Bash is unavailable on PATH")
	}
	for _, definition := range starterJobDefinitions {
		t.Run(definition.id, func(t *testing.T) {
			source := embeddedStarterJobScript(definition.scriptName)
			if !strings.HasPrefix(source, "#!/usr/bin/env bash\n") {
				t.Fatal("starter job source is not a Bash script")
			}
			command := exec.Command("bash", "-n")
			command.Stdin = strings.NewReader(source)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("bash -n failed: %v: %s", err, output)
			}
		})
	}
}

func TestOpenChamberScriptKeepsTheProbeLoopbackAndRestricted(t *testing.T) {
	source := embeddedStarterJobScript("openchamber-free-usage.sh")
	for _, required := range []string{
		"--noproxy '*'",
		"openchamber-guard",
		"/api/openchamber/directory",
		"/api/experimental/session/",
		"deepseek-v4.1-flash-free",
		"effect:\"deny\"",
	} {
		if !strings.Contains(source, required) {
			t.Errorf("OpenChamber Bash source is missing %q", required)
		}
	}
}
