package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"wasmgate/internal/plugindev"
	gotemplate "wasmgate/plugins/go/template"
	plugintemplate "wasmgate/plugins/rust/template"
)

// runPluginCommand implements "wasmgate plugin ..." without touching the
// process-wide flag set, so the plain "wasmgate -config ..." path keeps its
// existing flags and defaults. It returns the process exit code.
func runPluginCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		pluginUsage(stderr)
		return 1
	}
	switch args[0] {
	case "run":
		return pluginRun(args[1:], stdout, stderr)
	case "test":
		return pluginTest(args[1:], stdout, stderr)
	case "new":
		return pluginNew(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		pluginUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "plugin: unknown command %q\n", args[0])
		pluginUsage(stderr)
		return 1
	}
}

func pluginUsage(w io.Writer) {
	fmt.Fprint(w, `usage: wasmgate plugin <command> [options]

commands:
  wasmgate plugin run  --wasm FILE --fixture FILE [--json]
        run one .wasm on one JSON fixture
  wasmgate plugin test --wasm FILE --fixtures DIR [--json]
        run every *.json fixture in DIR and report pass/fail
  wasmgate plugin new  NAME [--lang rust|go] [--dir DIR]
        create a guest project from the embedded template (default dir: plugins,
        default language: rust)`)
}

func pluginRun(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("wasmgate plugin run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: wasmgate plugin run --wasm FILE --fixture FILE [--json]\n")
		fs.PrintDefaults()
	}
	wasm := fs.String("wasm", "", "path to the compiled ABI v4 module")
	fixturePath := fs.String("fixture", "", "path to one JSON fixture")
	jsonOut := fs.Bool("json", false, "write the result as JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "plugin run: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 1
	}
	if *wasm == "" || *fixturePath == "" {
		fs.Usage()
		return 1
	}

	fixture, err := readFixture(*fixturePath)
	if err != nil {
		fmt.Fprintf(stderr, "plugin run: %v\n", err)
		return 1
	}
	result, err := plugindev.Run(context.Background(), *wasm, fixture)
	if err != nil {
		fmt.Fprintf(stderr, "plugin run: %v\n", err)
		return 1
	}
	if *jsonOut {
		report := struct {
			Name  string `json:"name,omitempty"`
			Phase string `json:"phase"`
			plugindev.Result
		}{Name: fixture.Name, Phase: fixture.Phase, Result: result}
		if err := writeJSON(stdout, report); err != nil {
			fmt.Fprintf(stderr, "plugin run: %v\n", err)
			return 1
		}
		return 0
	}
	printRunReport(stdout, fixture, result)
	return 0
}

// readFixture parses one fixture and rejects unknown keys so a typo in a field
// name fails instead of silently weakening the test.
func readFixture(path string) (plugindev.Fixture, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- the path is the user's CLI argument
	if err != nil {
		return plugindev.Fixture{}, fmt.Errorf("read fixture: %w", err)
	}
	var fixture plugindev.Fixture
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fixture); err != nil {
		return plugindev.Fixture{}, fmt.Errorf("decode fixture %s: %w", path, err)
	}
	return fixture, nil
}

func printRunReport(w io.Writer, fixture plugindev.Fixture, result plugindev.Result) {
	name := fixture.Name
	if name == "" {
		name = "-"
	}
	fmt.Fprintf(w, "fixture:   %s\n", name)
	fmt.Fprintf(w, "phase:     %s\n", fixture.Phase)
	if len(fixture.Headers) == 0 {
		fmt.Fprintf(w, "block:     %d bytes\n", len(fixture.Block))
	} else {
		fmt.Fprintf(w, "block:     %d bytes + %d header lines\n", len(fixture.Block), len(fixture.Headers))
	}
	fmt.Fprintf(w, "verdict:   %s\n", plugindev.VerdictName(result.Verdict))
	switch {
	case result.Mutation == nil:
		fmt.Fprintln(w, "mutation:  none")
	case len(*result.Mutation) == 0:
		fmt.Fprintln(w, "mutation:  0 bytes (present, empty)")
	default:
		fmt.Fprintf(w, "mutation:  %d bytes\n", len(*result.Mutation))
		fmt.Fprint(w, hex.Dump(*result.Mutation))
	}
	switch {
	case result.BodyReplace == nil:
		fmt.Fprintln(w, "replace:   none")
	case len(*result.BodyReplace) == 0:
		fmt.Fprintln(w, "replace:   0 bytes (present, empty)")
	default:
		fmt.Fprintf(w, "replace:   %d bytes\n", len(*result.BodyReplace))
		fmt.Fprint(w, hex.Dump(*result.BodyReplace))
	}
	if result.State == nil {
		fmt.Fprintln(w, "state:     none")
	} else {
		fmt.Fprintf(w, "state:     %d bytes\n", len(*result.State))
	}
	fmt.Fprintf(w, "elapsed:   %s\n", result.Elapsed)
	fmt.Fprintf(w, "discarded: %s\n", yesNo(result.Discarded))
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func pluginTest(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("wasmgate plugin test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: wasmgate plugin test --wasm FILE --fixtures DIR [--json]\n")
		fs.PrintDefaults()
	}
	wasm := fs.String("wasm", "", "path to the compiled ABI v4 module")
	dir := fs.String("fixtures", "", "directory with *.json fixtures")
	jsonOut := fs.Bool("json", false, "write the report as JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "plugin test: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 1
	}
	if *wasm == "" || *dir == "" {
		fs.Usage()
		return 1
	}

	names, err := fixtureFiles(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "plugin test: %v\n", err)
		return 1
	}
	if len(names) == 0 {
		fmt.Fprintf(stderr, "plugin test: no *.json fixtures in %s\n", *dir)
		return 1
	}

	report := pluginTestReport{Wasm: *wasm, Fixtures: *dir}
	for _, name := range names {
		entry := pluginTestEntry{File: name}
		fixture, err := readFixture(filepath.Join(*dir, name))
		if err == nil {
			entry.Name = fixture.Name
			if entry.Name == "" {
				entry.Name = strings.TrimSuffix(name, ".json")
			}
			var result plugindev.Result
			result, err = plugindev.Run(context.Background(), *wasm, fixture)
			if err == nil {
				entry.Result = &result
			}
		}
		if err != nil {
			entry.Error = err.Error()
			report.Failed++
			if !*jsonOut {
				fmt.Fprintf(stdout, "FAIL %s: %v\n", name, err)
			}
		} else {
			report.Passed++
			if !*jsonOut {
				fmt.Fprintf(stdout, "PASS %s\n", name)
			}
		}
		entry.Passed = err == nil
		report.Results = append(report.Results, entry)
	}
	if !*jsonOut {
		noun := "fixtures"
		if len(names) == 1 {
			noun = "fixture"
		}
		fmt.Fprintf(stdout, "%d %s: %d passed, %d failed\n", len(names), noun, report.Passed, report.Failed)
	} else if err := writeJSON(stdout, report); err != nil {
		fmt.Fprintf(stderr, "plugin test: %v\n", err)
		return 1
	}
	if report.Failed != 0 {
		return 1
	}
	return 0
}

type pluginTestReport struct {
	Wasm     string            `json:"wasm"`
	Fixtures string            `json:"fixtures"`
	Passed   int               `json:"passed"`
	Failed   int               `json:"failed"`
	Results  []pluginTestEntry `json:"results"`
}

type pluginTestEntry struct {
	File   string            `json:"file"`
	Name   string            `json:"name,omitempty"`
	Passed bool              `json:"passed"`
	Error  string            `json:"error,omitempty"`
	Result *plugindev.Result `json:"result,omitempty"`
}

// fixtureFiles returns the sorted *.json file names in dir. It does not recurse:
// one directory is one test suite.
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

func pluginNew(args []string, stdout, stderr io.Writer) int {
	const usage = "usage: wasmgate plugin new NAME [--lang rust|go] [--dir DIR]\n"
	var name, dir, lang string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			fmt.Fprint(stdout, usage)
			return 0
		case arg == "--dir" || arg == "-dir":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "plugin new: --dir requires a value")
				return 1
			}
			dir = args[i+1]
			i++
		case strings.HasPrefix(arg, "--dir="):
			dir = strings.TrimPrefix(arg, "--dir=")
		case strings.HasPrefix(arg, "-dir="):
			dir = strings.TrimPrefix(arg, "-dir=")
		case arg == "--lang" || arg == "-lang":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "plugin new: --lang requires a value")
				return 1
			}
			lang = args[i+1]
			i++
		case strings.HasPrefix(arg, "--lang="):
			lang = strings.TrimPrefix(arg, "--lang=")
		case strings.HasPrefix(arg, "-lang="):
			lang = strings.TrimPrefix(arg, "-lang=")
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(stderr, "plugin new: unknown flag %q\n%s", arg, usage)
			return 1
		default:
			if name != "" {
				fmt.Fprintf(stderr, "plugin new: unexpected argument %q\n%s", arg, usage)
				return 1
			}
			name = arg
		}
	}
	if name == "" {
		fmt.Fprint(stderr, usage)
		return 1
	}
	if err := validatePluginName(name); err != nil {
		fmt.Fprintf(stderr, "plugin new: %v\n", err)
		return 1
	}
	if lang == "" {
		lang = "rust"
	}
	if lang != "rust" && lang != "go" {
		fmt.Fprintf(stderr, "plugin new: unsupported language %q; want rust or go\n", lang)
		return 1
	}
	if dir == "" {
		dir = "plugins"
	}
	target := filepath.Join(dir, name)
	if _, err := os.Stat(target); err == nil { // #nosec G703 -- the user names a local project directory
		fmt.Fprintf(stderr, "plugin new: %s already exists; refusing to overwrite\n", target)
		return 1
	} else if !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "plugin new: %v\n", err)
		return 1
	}
	if err := copyTemplate(target, lang); err != nil {
		_ = os.RemoveAll(target) // #nosec G703 -- removes the partially written directory created above
		fmt.Fprintf(stderr, "plugin new: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "created %s\n", target)
	if lang == "go" {
		fmt.Fprintf(stdout, "next: cd %s && tinygo build -o %s.wasm -target=wasm-unknown -gc=leaking -no-debug .\n", target, name)
	} else {
		fmt.Fprintf(stdout, "next: cd %s && cargo build --release --target wasm32-unknown-unknown\n", target)
	}
	return 0
}

func validatePluginName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("invalid project name %q", name)
	}
	if strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("project name %q must not contain path separators", name)
	}
	return nil
}

// copyTemplate writes the embedded template tree for lang into dst. The caller
// removes dst on error, so a partially written project never looks complete.
// The Rust template embeds its project at the filesystem root; the Go template
// keeps it in files/ because the project is a Go module of its own.
func copyTemplate(dst, lang string) error {
	fsys, root, err := templateTree(lang)
	if err != nil {
		return err
	}
	return fs.WalkDir(fsys, root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		var rel string
		if root == "." {
			if path == "." {
				return nil
			}
			rel = path
		} else {
			if path == root {
				return nil
			}
			rel = strings.TrimPrefix(path, root+"/")
		}
		if rel == "go.mod.tmpl" {
			rel = "go.mod"
		}
		target := filepath.Join(dst, filepath.FromSlash(rel))
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755) // #nosec G703 -- target is below the directory chosen by the user
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { // #nosec G703 -- target is below the directory chosen by the user
			return err
		}
		return os.WriteFile(target, data, 0o644) // #nosec G306,G703 -- template sources are readable project files
	})
}

// templateTree selects the embedded tree for a language.
func templateTree(lang string) (fs.FS, string, error) {
	switch lang {
	case "rust":
		return plugintemplate.FS, ".", nil
	case "go":
		return gotemplate.FS, gotemplate.Root, nil
	default:
		return nil, "", fmt.Errorf("unsupported language %q; want rust or go", lang)
	}
}

func writeJSON(w io.Writer, value any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}
