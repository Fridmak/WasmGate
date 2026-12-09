// Package conformance runs language-independent plugin fixtures against every
// reference build of the same policy and compares the verdicts.
package conformance

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/plugindev"
)

// ipguardBuilds are the reference builds of the ipguard policy. The fixtures
// say nothing about the source language: both modules are loaded by the
// production engine and must reach the same verdict.
var ipguardBuilds = []struct {
	name string
	path string
}{
	{name: "rust", path: filepath.Join("..", "..", "plugins", "rust", "examples", "ipguard", "ipguard.wasm")},
	{name: "go", path: filepath.Join("..", "..", "plugins", "go", "examples", "ipguard", "ipguard.wasm")},
}

// TestIPGuardParity runs every fixture in ipguard/ against every build. Each
// fixture carries an Expect block, so plugindev.Run fails on a wrong verdict;
// the test then compares the builds with each other.
func TestIPGuardParity(t *testing.T) {
	names, err := fixtureFiles(filepath.Join("ipguard"))
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("no ipguard fixtures")
	}

	verdicts := make(map[string]map[string]abi4.Verdict)
	for _, build := range ipguardBuilds {
		if _, err := os.Stat(build.path); err != nil {
			t.Fatalf("%s build: %v", build.name, err)
		}
		verdicts[build.name] = make(map[string]abi4.Verdict)
		for _, name := range names {
			fixture := readFixture(t, filepath.Join("ipguard", name))
			result, err := plugindev.Run(context.Background(), build.path, fixture)
			if err != nil {
				t.Fatalf("%s %s: %v", build.name, name, err)
			}
			verdicts[build.name][name] = result.Verdict
		}
	}

	for _, name := range names {
		want := verdicts["rust"][name]
		if got := verdicts["go"][name]; got != want {
			t.Errorf("%s: rust verdict %s, go verdict %s", name, plugindev.VerdictName(want), plugindev.VerdictName(got))
		}
	}
}

// fixtureFiles returns the sorted *.json names in dir.
func fixtureFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names, nil
}

// readFixture decodes one fixture and requires an Expect block: a fixture
// without one would pass on any verdict and make the parity check vacuous.
func readFixture(t *testing.T, path string) plugindev.Fixture {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var fixture plugindev.Fixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if fixture.Expect == nil {
		t.Fatalf("%s has no expect block", path)
	}
	return fixture
}
