// Package gotemplate embeds the Go guest project copied by
// "wasmgate plugin new NAME --lang go".
//
// The project lives in files/, a self-contained Go module that points at
// plugins/go/sdk with a relative replace. embed.FS carries it into the CLI, so
// creating a project does not need a checkout; Root names the directory inside
// FS that becomes the project.
package gotemplate

import "embed"

// Root is the directory inside FS whose contents are copied into the new
// project.
const Root = "files"

// FS holds the template tree: go.mod, main.go, exports.go, main_test.go,
// README.md and fixtures/allow.json.
//
//go:embed all:files
var FS embed.FS
