package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runPlugin(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runPluginCommand(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

func TestPluginRunHumanReport(t *testing.T) {
	code, stdout, stderr := runPlugin(t, "run",
		"--wasm", filepath.Join("..", "..", "plugins", "rust", "examples", "http_guard", "http_guard.wasm"),
		"--fixture", filepath.Join("..", "..", "internal", "plugindev", "testdata", "http_guard", "allow.json"),
	)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	for _, want := range []string{"phase:     request_headers", "verdict:   allow", "mutation:  none", "discarded: no"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("report %q does not contain %q", stdout, want)
		}
	}
}

func TestPluginRunJSONReport(t *testing.T) {
	code, stdout, stderr := runPlugin(t, "run",
		"--wasm", filepath.Join("..", "..", "plugins", "rust", "examples", "http_guard", "http_guard.wasm"),
		"--fixture", filepath.Join("..", "..", "internal", "plugindev", "testdata", "http_guard", "allow.json"),
		"--json",
	)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	var report struct {
		Name    string `json:"name"`
		Phase   string `json:"phase"`
		Verdict int    `json:"verdict"`
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("decode JSON report: %v\n%s", err, stdout)
	}
	if report.Name != "http-guard-allow" || report.Phase != "request_headers" || report.Verdict != 0 {
		t.Fatalf("report = %+v", report)
	}
}

func TestPluginTestSummaryAndExitCode(t *testing.T) {
	fixtures := t.TempDir()
	pass := filepath.Join("..", "..", "internal", "plugindev", "testdata", "ipguard", "allow.json")
	copyFile(t, pass, filepath.Join(fixtures, "pass.json"))
	raw, err := os.ReadFile(pass)
	if err != nil {
		t.Fatal(err)
	}
	fail := strings.ReplaceAll(string(raw), "127.0.0.1", "127.0.0.99")
	if err := os.WriteFile(filepath.Join(fixtures, "fail.json"), []byte(fail), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runPlugin(t, "test",
		"--wasm", filepath.Join("..", "..", "plugins", "rust", "examples", "ipguard", "ipguard.wasm"),
		"--fixtures", fixtures,
	)
	if code != 1 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	for _, want := range []string{"PASS pass.json", "FAIL fail.json", "2 fixtures: 1 passed, 1 failed"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("output %q does not contain %q", stdout, want)
		}
	}

	code, stdout, stderr = runPlugin(t, "test",
		"--wasm", filepath.Join("..", "..", "plugins", "rust", "examples", "ipguard", "ipguard.wasm"),
		"--fixtures", fixtures,
		"--json",
	)
	if code != 1 {
		t.Fatalf("JSON exit = %d, stderr = %s", code, stderr)
	}
	var report pluginTestReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, stdout)
	}
	if report.Passed != 1 || report.Failed != 1 || len(report.Results) != 2 {
		t.Fatalf("report = %+v", report)
	}
	passed := 0
	for _, entry := range report.Results {
		if entry.Passed {
			passed++
		} else if entry.Error == "" {
			t.Fatalf("failed entry has no error: %+v", entry)
		}
	}
	if passed != 1 {
		t.Fatalf("JSON report marks %d fixtures passed, want 1: %+v", passed, report.Results)
	}
}

func TestPluginTestAllPassReturnsZero(t *testing.T) {
	fixtures := t.TempDir()
	pass := filepath.Join("..", "..", "internal", "plugindev", "testdata", "ipguard", "allow.json")
	copyFile(t, pass, filepath.Join(fixtures, "pass.json"))

	code, stdout, stderr := runPlugin(t, "test",
		"--wasm", filepath.Join("..", "..", "plugins", "rust", "examples", "ipguard", "ipguard.wasm"),
		"--fixtures", fixtures,
	)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "1 fixture: 1 passed, 0 failed") {
		t.Fatalf("output = %q", stdout)
	}
}

func TestPluginNewCopiesTemplateAndRefusesOverwrite(t *testing.T) {
	dir := t.TempDir()
	code, stdout, stderr := runPlugin(t, "new", "demo", "--dir", dir)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "created") {
		t.Fatalf("output = %q", stdout)
	}
	target := filepath.Join(dir, "demo")
	for _, rel := range []string{"Cargo.toml", "Cargo.lock", "README.md", ".gitignore", "src/lib.rs", ".cargo/config.toml", "fixtures/allow.json"} {
		if _, err := os.Stat(filepath.Join(target, rel)); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(target, "embed.go")); !os.IsNotExist(err) {
		t.Fatalf("template copied its embed.go: %v", err)
	}
	readme, err := os.ReadFile(filepath.Join(target, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "wg-sdk") || !strings.Contains(string(readme), "cargo test") {
		t.Fatalf("README does not describe the SDK template: %s", readme)
	}
	lib, err := os.ReadFile(filepath.Join(target, "src", "lib.rs"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lib), "plugin!(wg_sdk::caps::") {
		t.Fatalf("template lib.rs does not use the SDK macro: %s", lib)
	}
	libPath := filepath.Join(target, "src", "lib.rs")
	if err := os.WriteFile(libPath, []byte("// keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, _, stderr = runPlugin(t, "new", "demo", "--dir", dir)
	if code != 1 {
		t.Fatalf("second new exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stderr, "already exists") {
		t.Fatalf("stderr = %q", stderr)
	}
	kept, err := os.ReadFile(libPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(kept) != "// keep me\n" {
		t.Fatalf("existing file was overwritten: %q", kept)
	}
}

func TestPluginNewGoTemplate(t *testing.T) {
	dir := t.TempDir()
	code, stdout, stderr := runPlugin(t, "new", "guard", "--lang", "go", "--dir", dir)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "tinygo build") {
		t.Fatalf("output does not describe the Go build: %q", stdout)
	}
	target := filepath.Join(dir, "guard")
	for _, rel := range []string{"go.mod", "main.go", "exports.go", "main_test.go", "README.md", "fixtures/allow.json"} {
		if _, err := os.Stat(filepath.Join(target, rel)); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(target, "embed.go")); !os.IsNotExist(err) {
		t.Fatalf("Go template copied its embed.go: %v", err)
	}
	main, err := os.ReadFile(filepath.Join(target, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(main), "wg.Handle(inspect)") {
		t.Fatalf("main.go does not register the policy: %s", main)
	}
	exports, err := os.ReadFile(filepath.Join(target, "exports.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(exports), "//go:wasmexport on_event") {
		t.Fatalf("exports.go does not declare on_event: %s", exports)
	}
	mod, err := os.ReadFile(filepath.Join(target, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mod), "wasmgate/plugins/go/sdk") {
		t.Fatalf("go.mod does not depend on the Go SDK: %s", mod)
	}
}

func TestPluginNewRejectsUnknownLanguage(t *testing.T) {
	dir := t.TempDir()
	code, _, stderr := runPlugin(t, "new", "demo", "--lang", "zig", "--dir", dir)
	if code != 1 {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(stderr, "unsupported language") {
		t.Fatalf("stderr = %q", stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "demo")); !os.IsNotExist(err) {
		t.Fatalf("rejected template created a directory: %v", err)
	}
}

func TestPluginHelp(t *testing.T) {
	code, stdout, _ := runPlugin(t, "-h")
	if code != 0 {
		t.Fatalf("exit = %d", code)
	}
	for _, want := range []string{"plugin run", "plugin test", "plugin new"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("usage %q does not contain %q", stdout, want)
		}
	}
}
